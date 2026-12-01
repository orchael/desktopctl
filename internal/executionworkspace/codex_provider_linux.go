package executionworkspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// CodexProviderBinding is constructed by the trusted launcher, never by the
// run user. The fence verifies WorkspaceID against the current lease and must
// cancel the callback context as soon as authority is lost.
type CodexProviderBinding struct {
	Workspace   Request
	WorkspaceID string
	RunUID      uint32
	Model       string
}

type CodexProviderFence func(context.Context, CodexProviderBinding, func(context.Context) error) error

type codexProviderRelay struct {
	capability providerCapability
	binding    CodexProviderBinding
	fence      CodexProviderFence
}

// ServeCodexProvider serves HTTP over a dedicated Unix listener held by the
// privileged launcher. Bridge must connect Codex's HTTP client to this socket
// through an isolated, lease-local adapter. No TCP listener is opened here.
func ServeCodexProvider(ctx context.Context, listener *net.UnixListener, binding CodexProviderBinding,
	client ExecutionSecrets, fence CodexProviderFence) error {
	if listener == nil {
		return ErrBridgeWorkUnavailable
	}
	relay, err := hostCodexProvider(binding, client, fence)
	if err != nil {
		return err
	}
	return relay.serve(ctx, listener)
}

// VerifyCodexProviderInference is a host-only preflight. It sends a constant
// prompt and requires completed text output under the held workspace fence.
// The caller still needs a working app-server connection and host gate before
// it may advertise runtime readiness.
func VerifyCodexProviderInference(ctx context.Context, binding CodexProviderBinding, client ExecutionSecrets, fence CodexProviderFence) error {
	relay, err := hostCodexProvider(binding, client, fence)
	if err != nil {
		return err
	}
	return relay.verifyInference(ctx)
}

func hostCodexProvider(binding CodexProviderBinding, client ExecutionSecrets, fence CodexProviderFence) (codexProviderRelay, error) {
	if os.Geteuid() != 0 || client == nil || fence == nil || !isCodexRunUID(binding.RunUID) {
		return codexProviderRelay{}, ErrBridgeWorkUnavailable
	}
	config, err := readRootPrivateFile("/etc/desktopctl/execution-bootstrap.json")
	if err != nil {
		return codexProviderRelay{}, ErrBridgeWorkUnavailable
	}
	relay := codexProviderRelay{
		capability: providerCapability{workspaceRoot: HostWorkspaceRoot, hostConfig: config, secrets: client},
		binding:    binding, fence: fence,
	}
	if !relay.valid() {
		return codexProviderRelay{}, ErrBridgeWorkUnavailable
	}
	return relay, nil
}

func isCodexRunUID(uid uint32) bool {
	account, err := user.Lookup("desktop-execution")
	return err == nil && uid > 0 && account.Uid == strconv.FormatUint(uint64(uid), 10)
}

func (r codexProviderRelay) verifyInference(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	payload, err := json.Marshal(map[string]any{
		"model": r.binding.Model, "store": false, "stream": true, "max_output_tokens": 128,
		"input": []any{map[string]any{"type": "message", "role": "user",
			"content": []any{map[string]string{"type": "input_text", "text": "Reply with OK."}}}},
	})
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	completed := false
	err = r.fence(ctx, r.binding, func(held context.Context) error {
		body, err := r.infer(held, payload)
		if err != nil || !completedInferenceText(body) || held.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		completed = true
		return nil
	})
	if err != nil || !completed || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}

type codexPeerUID struct{}

func (r codexProviderRelay) serve(ctx context.Context, listener *net.UnixListener) error {
	active := make(chan struct{}, 1)
	var mu sync.Mutex
	var requests sync.WaitGroup
	closed := false
	server := &http.Server{
		Handler: http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
			mu.Lock()
			if closed {
				mu.Unlock()
				out.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			select {
			case active <- struct{}{}:
				requests.Add(1)
				mu.Unlock()
				defer requests.Done()
				defer func() { <-active }()
				r.handle(out, req)
			default:
				mu.Unlock()
				out.WriteHeader(http.StatusTooManyRequests)
			}
		}),
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 100 * time.Second,
		MaxHeaderBytes: 8192,
		BaseContext:    func(net.Listener) context.Context { return ctx },
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			peer, ok := conn.(*net.UnixConn)
			if !ok {
				return ctx
			}
			raw, err := peer.SyscallConn()
			if err != nil {
				return ctx
			}
			var cred *unix.Ucred
			var credErr error
			if raw.Control(func(fd uintptr) { cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }) != nil ||
				credErr != nil || cred == nil {
				return ctx
			}
			return context.WithValue(ctx, codexPeerUID{}, cred.Uid)
		},
	}
	server.SetKeepAlivesEnabled(false)
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.Serve(listener)
	mu.Lock()
	closed = true
	mu.Unlock()
	_ = server.Close()
	requests.Wait()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return ErrBridgeWorkUnavailable
	}
	return nil
}

func (r codexProviderRelay) valid() bool {
	w := r.binding.Workspace
	return r.fence != nil && r.binding.RunUID > 0 && leasePattern.MatchString(r.binding.WorkspaceID) &&
		r.binding.WorkspaceID != w.LeaseID && leasePattern.MatchString(w.LeaseID) && w.Generation > 0 &&
		repoPattern.MatchString(w.Repository) && revisionPattern.MatchString(w.BaseRevision) &&
		providerModel.MatchString(r.binding.Model)
}

func (r codexProviderRelay) handle(out http.ResponseWriter, req *http.Request) {
	out.Header().Set("Cache-Control", "no-store")
	uid, ok := req.Context().Value(codexPeerUID{}).(uint32)
	if !r.valid() || !ok || uid != r.binding.RunUID {
		out.WriteHeader(http.StatusForbidden)
		return
	}
	if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" || req.URL.RawQuery != "" {
		out.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(out, req.Body, 512<<10))
	if err != nil {
		out.WriteHeader(http.StatusBadRequest)
		return
	}
	payload, err := codexResponsesPayload(raw, r.binding.Model)
	if err != nil {
		out.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 90*time.Second)
	defer cancel()
	var sent bool
	err = r.fence(ctx, r.binding, func(held context.Context) error {
		if sent {
			return ErrBridgeWorkUnavailable
		}
		data, err := r.infer(held, payload)
		if err != nil || held.Err() != nil || ctx.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		sent = true
		out.Header().Set("Content-Type", "text/event-stream")
		stop := context.AfterFunc(held, func() {
			_ = http.NewResponseController(out).SetWriteDeadline(time.Now())
		})
		defer stop()
		_, err = out.Write(data)
		return err
	})
	if err != nil || !sent {
		if !sent {
			out.WriteHeader(http.StatusServiceUnavailable)
		}
		return
	}
}

func codexResponsesPayload(raw []byte, model string) ([]byte, error) {
	var payload map[string]json.RawMessage
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		return nil, ErrBridgeWorkUnavailable
	}
	var requested string
	if json.Unmarshal(payload["model"], &requested) != nil || requested != model ||
		!bytes.Equal(payload["stream"], []byte("true")) ||
		!bytes.Equal(payload["store"], []byte("false")) {
		return nil, ErrBridgeWorkUnavailable
	}
	for field := range payload {
		switch field {
		case "model", "stream", "store", "input", "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "include", "text", "prompt_cache_key", "client_metadata":
		default:
			return nil, ErrBridgeWorkUnavailable
		}
	}
	var input []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(payload["input"], &input) != nil || len(input) == 0 {
		return nil, ErrBridgeWorkUnavailable
	}
	for _, item := range input {
		switch item.Type {
		case "message":
			var parts []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(item.Content, &parts) != nil || len(parts) == 0 {
				return nil, ErrBridgeWorkUnavailable
			}
			for _, part := range parts {
				if part.Type != "input_text" && part.Type != "output_text" && part.Type != "refusal" {
					return nil, ErrBridgeWorkUnavailable
				}
			}
		case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "reasoning":
		default:
			return nil, ErrBridgeWorkUnavailable
		}
	}
	delete(payload, "client_metadata")
	var tools []codexTool
	if value, present := payload["tools"]; present && json.Unmarshal(value, &tools) != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	for _, tool := range tools {
		if !tool.local() {
			return nil, ErrBridgeWorkUnavailable
		}
	}
	payload["max_output_tokens"] = json.RawMessage("4096")
	return json.Marshal(payload)
}

type codexTool struct {
	Type  string `json:"type"`
	Tools []struct {
		Type string `json:"type"`
	} `json:"tools"`
}

func (tool codexTool) local() bool {
	switch tool.Type {
	case "function", "custom":
		return len(tool.Tools) == 0
	case "namespace":
		for _, nested := range tool.Tools {
			if nested.Type != "function" && nested.Type != "custom" {
				return false
			}
		}
		return len(tool.Tools) > 0
	default:
		return false
	}
}

func (r codexProviderRelay) infer(ctx context.Context, payload []byte) ([]byte, error) {
	w := r.binding.Workspace
	state, err := Apply(ctx, r.capability.workspaceRoot, "status", Request{LeaseID: w.LeaseID, Generation: w.Generation}, nil)
	if err != nil || state.State != "ready" || state.Request != w || ctx.Err() != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	cfg, err := parseExecutionHostConfig(r.capability.hostConfig)
	owner, _, _ := strings.Cut(w.Repository, "/")
	if err != nil || cfg.AgentSecret != "/desktopctl/dev/"+cfg.Region+"/"+strings.ToLower(owner)+"/agents" {
		return nil, ErrBridgeWorkUnavailable
	}
	keys, err := LoadExecutionProviderCredentials(ctx, r.capability.secrets, r.capability.hostConfig)
	key := keys["OPENAI_API_KEY"]
	if err != nil || key == "" || ctx.Err() != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.openai.com/v1/responses", bytes.NewReader(payload))
	if err != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	transport := r.capability.transport
	if transport == nil {
		transport = &http.Transport{DisableKeepAlives: true}
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || kind != "text/event-stream" {
		return nil, ErrBridgeWorkUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(body) > 2<<20 || bytes.Contains(body, []byte(key)) || ctx.Err() != nil ||
		!completedCodexResponse(body, key) {
		return nil, ErrBridgeWorkUnavailable
	}
	return body, nil
}

func completedCodexResponse(body []byte, key string) bool {
	scan := bufio.NewScanner(bytes.NewReader(body))
	scan.Buffer(make([]byte, 4096), 2<<20)
	completed := false
	for scan.Scan() {
		line := scan.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[len("data:"):])
		if bytes.Equal(data, []byte("[DONE]")) {
			continue
		}
		var event struct {
			Type     string `json:"type"`
			Response struct {
				Status string            `json:"status"`
				Output []json.RawMessage `json:"output"`
			} `json:"response"`
		}
		var decoded any
		if json.Unmarshal(data, &event) != nil || json.Unmarshal(data, &decoded) != nil {
			return false
		}
		normalized, err := json.Marshal(decoded)
		if err != nil || bytes.Contains(normalized, []byte(key)) {
			return false
		}
		switch event.Type {
		case "response.completed":
			completed = event.Response.Status == "completed" && len(event.Response.Output) > 0
		case "error", "response.failed", "response.incomplete":
			return false
		}
	}
	return completed && scan.Err() == nil
}

func completedInferenceText(body []byte) bool {
	for _, line := range bytes.Split(body, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		var event struct {
			Type     string `json:"type"`
			Response struct {
				Output []struct {
					Type    string `json:"type"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal(bytes.TrimSpace(line[5:]), &event) != nil || event.Type != "response.completed" {
			continue
		}
		for _, item := range event.Response.Output {
			if item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type == "output_text" && strings.TrimSpace(part.Text) != "" {
					return true
				}
			}
		}
	}
	return false
}
