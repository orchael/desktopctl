package executionworkspace

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

const fixtureCodexInput = `{"model":"fixture-model","store":false,"stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello"}]}]}`
const fixtureCodexOutput = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\"}]}}\n\n"

func TestCodexProviderRelay(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	workspace := Request{LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1,
		Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40)}
	_, err := Apply(ctx, root, "prepare", workspace, func(_ context.Context, path, _, _ string) error { return os.Mkdir(path, 0700) })
	if err != nil {
		t.Fatal(err)
	}
	const key = "fixture-provider-key"
	for _, tc := range []struct {
		name, input, body                       string
		status, expected                        int
		wrongPeer, wrongWorkspace, denied, lost bool
		calls                                   int
	}{
		{name: "unauthorized kernel peer", wrongPeer: true, expected: 403},
		{name: "wrong workspace", wrongWorkspace: true, expected: 503},
		{name: "stale lease or unauthorized workspace UUID", denied: true, expected: 503},
		{name: "wrong model", input: strings.ReplaceAll(fixtureCodexInput, "fixture-model", "unapproved"), expected: 400},
		{name: "remote tool", input: strings.TrimSuffix(fixtureCodexInput, "}") + `,"tools":[{"type":"mcp","server_url":"https://outside.invalid"}]}`, expected: 400},
		{name: "remote tool inside namespace", input: strings.TrimSuffix(fixtureCodexInput, "}") + `,"tools":[{"type":"namespace","tools":[{"type":"mcp"}]}]}`, expected: 400},
		{name: "Codex namespaced local tools", input: strings.TrimSuffix(fixtureCodexInput, "}") + `,"client_metadata":{"fixture":"ignored"},"tools":[{"type":"namespace","name":"shell","tools":[{"type":"function","name":"run"}]}]}`, status: 200, body: fixtureCodexOutput, expected: 200, calls: 1},
		{name: "redirect", status: 302, expected: 503, calls: 1},
		{name: "provider denial", status: 401, expected: 503, calls: 1},
		{name: "incomplete inference", status: 200, body: "data: {\"type\":\"response.created\"}\n\n", expected: 503, calls: 1},
		{name: "credential leaked in upstream body", status: 200, body: fixtureCodexOutput + "data: {\"delta\":\"fixture\\u002dprovider-key\"}\n\n", expected: 503, calls: 1},
		{name: "fence loss", status: 200, body: fixtureCodexOutput, lost: true, expected: 503, calls: 1},
		{name: "successful inference after recovery", status: 200, body: fixtureCodexOutput, expected: 200, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetches, calls := 0, 0
			relay := codexProviderRelay{
				binding: CodexProviderBinding{Workspace: workspace,
					WorkspaceID: "22222222-2222-2222-2222-222222222222", RunUID: 1001, Model: "fixture-model"},
				capability: providerCapability{workspaceRoot: root, hostConfig: []byte(hostFixture),
					secrets: gitSecretFixture(func(in *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
						fetches++
						if aws.ToString(in.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/agents" || aws.ToString(in.VersionStage) != "AWSCURRENT" {
							t.Fatal("unexpected credential source")
						}
						return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"OPENAI_API_KEY":"` + key + `","AWS_SECRET_ACCESS_KEY":"host-only"}`)}, nil
					}),
				},
			}
			if tc.wrongWorkspace {
				relay.binding.Workspace.BaseRevision = strings.Repeat("b", 40)
			}
			var lose context.CancelFunc
			relay.fence = func(ctx context.Context, binding CodexProviderBinding, fn func(context.Context) error) error {
				if tc.denied {
					return ErrFence
				}
				if binding != relay.binding {
					t.Fatal("wrong exact fence binding")
				}
				held, cancel := context.WithCancel(ctx)
				lose = cancel
				defer cancel()
				return fn(held)
			}
			relay.capability.transport = providerRoundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() != "https://api.openai.com/v1/responses" || req.Method != "POST" ||
					req.Header.Get("Authorization") != "Bearer "+key || req.Header.Get("X-Caller-Secret") != "" {
					t.Fatal("unexpected provider request")
				}
				var payload map[string]any
				if json.NewDecoder(req.Body).Decode(&payload) != nil || payload["max_output_tokens"] != float64(4096) ||
					payload["store"] != false || payload["model"] != "fixture-model" || payload["client_metadata"] != nil {
					t.Fatal("unexpected bounded payload")
				}
				if tc.lost {
					lose()
					if req.Context().Err() == nil {
						t.Fatal("provider was not cancelled")
					}
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"text/event-stream"},
					"Location": {"https://outside.invalid"}, "Set-Cookie": {"untrusted"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			input := tc.input
			if input == "" {
				input = fixtureCodexInput
			}
			uid := relay.binding.RunUID
			if tc.wrongPeer {
				uid++
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(input)).
				WithContext(context.WithValue(ctx, codexPeerUID{}, uid))
			req.Header.Set("Authorization", "Bearer untrusted")
			req.Header.Set("X-Caller-Secret", "untrusted")
			response := httptest.NewRecorder()
			relay.handle(response, req)
			if response.Code != tc.expected || calls != tc.calls || fetches != tc.calls {
				t.Fatalf("unexpected HTTP status %d, provider calls %d, fetches %d", response.Code, calls, fetches)
			}
			if response.Header().Get("Location") != "" || response.Header().Get("Set-Cookie") != "" ||
				strings.Contains(response.Body.String(), key) || strings.Contains(response.Body.String(), "host-only") {
				t.Fatal("relay output carried privileged data")
			}
			if tc.expected == 200 && response.Body.String() != fixtureCodexOutput {
				t.Fatal("completed inference missing")
			}
		})
	}
}

func TestCodexInferencePreflight(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	workspace := Request{
		LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1,
		Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40),
	}
	_, err := Apply(ctx, root, "prepare", workspace, func(_ context.Context, path, _, _ string) error {
		return os.Mkdir(path, 0700)
	})
	if err != nil {
		t.Fatal(err)
	}
	relay := codexProviderRelay{
		binding: CodexProviderBinding{Workspace: workspace, WorkspaceID: "22222222-2222-2222-2222-222222222222", RunUID: 1001, Model: "fixture-model"},
		capability: providerCapability{workspaceRoot: root, hostConfig: []byte(hostFixture),
			secrets: gitSecretFixture(func(*secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
				return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"OPENAI_API_KEY":"fixture-key"}`)}, nil
			}),
		},
		fence: func(ctx context.Context, _ CodexProviderBinding, run func(context.Context) error) error {
			return run(ctx)
		},
	}
	for _, test := range []struct {
		name, response string
		status         int
		want           bool
	}{
		{name: "missing inference permission", status: http.StatusUnauthorized},
		{name: "empty model output", status: http.StatusOK, response: fixtureCodexOutput},
		{name: "completed text inference", status: http.StatusOK, response: strings.Replace(fixtureCodexOutput, `{"type":"message"}`, `{"type":"message","content":[{"type":"output_text","text":"OK"}]}`, 1), want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			relay.capability.transport = providerRoundTrip(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil || !strings.Contains(string(body), "Reply with OK.") || !strings.Contains(string(body), `"max_output_tokens":128`) {
					t.Fatal("unexpected preflight request")
				}
				return &http.Response{StatusCode: test.status, Header: http.Header{"Content-Type": {"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(test.response))}, nil
			})
			if err := relay.verifyInference(ctx); (err == nil) != test.want {
				t.Fatalf("unexpected preflight result: %v", err)
			}
		})
	}
}

func TestCodexRelayChecksKernelPeer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	address := &net.UnixAddr{Name: filepath.Join(t.TempDir(), "provider.sock"), Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	relay := codexProviderRelay{
		binding: CodexProviderBinding{
			Workspace: Request{LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1,
				Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40)},
			WorkspaceID: "22222222-2222-2222-2222-222222222222", RunUID: uint32(os.Geteuid() + 1), Model: "fixture-model",
		},
		fence: func(context.Context, CodexProviderBinding, func(context.Context) error) error {
			t.Error("unauthorized kernel peer reached fence")
			return ErrFence
		},
	}
	done := make(chan error, 1)
	go func() { done <- relay.serve(ctx, listener) }()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", address.Name)
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local/v1/responses", strings.NewReader(fixtureCodexInput))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-UID", "1001")
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403, got %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
