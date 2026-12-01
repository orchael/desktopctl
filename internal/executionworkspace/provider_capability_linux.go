package executionworkspace

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var providerModel = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")

// ProviderFence authenticates the Bridge caller and holds authority for the
// exact workspace and approved provider model until the callback returns.
type ProviderFence func(context.Context, Request, string, func(context.Context) error) error

// VerifyHostOpenAIModel checks model access from the privileged host. Success
// grants no runtime readiness and does not prove inference permission.
func VerifyHostOpenAIModel(ctx context.Context, client ExecutionSecrets, fence ProviderFence, workspace Request, model string) error {
	if fence == nil || os.Geteuid() != 0 {
		return ErrBridgeWorkUnavailable
	}
	config, err := readRootPrivateFile("/etc/desktopctl/execution-bootstrap.json")
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	return (providerCapability{
		workspaceRoot: HostWorkspaceRoot, hostConfig: config, secrets: client, fence: fence,
	}).verify(ctx, workspace, model)
}

// providerCapability is the privileged side of the provider readiness check.
// The future Bridge caller must supply an authenticated, held provider fence
// for the exact workspace and approved model. A Git dispatch is not authority
// to spend provider credentials.
type providerCapability struct {
	workspaceRoot string
	hostConfig    []byte
	secrets       ExecutionSecrets
	fence         ProviderFence
	transport     http.RoundTripper
}

func (p providerCapability) verify(ctx context.Context, workspace Request, model string) error {
	if p.fence == nil || !leasePattern.MatchString(workspace.LeaseID) || workspace.Generation < 1 ||
		!repoPattern.MatchString(workspace.Repository) || !revisionPattern.MatchString(workspace.BaseRevision) ||
		!providerModel.MatchString(model) {
		return ErrBridgeWorkUnavailable
	}
	cfg, err := parseExecutionHostConfig(p.hostConfig)
	owner, _, _ := strings.Cut(workspace.Repository, "/")
	if err != nil || cfg.AgentSecret != "/desktopctl/dev/"+cfg.Region+"/"+strings.ToLower(owner)+"/agents" {
		return ErrBridgeWorkUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	verified := false
	err = p.fence(ctx, workspace, model, func(held context.Context) error {
		state, err := Apply(held, p.workspaceRoot, "status", Request{
			LeaseID: workspace.LeaseID, Generation: workspace.Generation,
		}, nil)
		if err != nil || state.State != "ready" || state.Request != workspace || held.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		keys, err := LoadExecutionProviderCredentials(held, p.secrets, p.hostConfig)
		if err != nil || keys["OPENAI_API_KEY"] == "" {
			return ErrBridgeWorkUnavailable
		}
		if err := p.checkOpenAIModel(held, model, keys["OPENAI_API_KEY"]); err != nil {
			return err
		}
		verified = true
		return nil
	})
	if err != nil || !verified || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}

func (p providerCapability) checkOpenAIModel(ctx context.Context, model, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.openai.com/v1/models/"+model, nil)
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+key)
	transport := p.transport
	if transport == nil {
		transport = &http.Transport{DisableKeepAlives: true}
	}
	// A single round trip bypasses redirect handling and environment proxies.
	response, err := transport.RoundTrip(req)
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return ErrBridgeWorkUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 16385))
	var result struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	if err != nil || len(data) > 16384 || json.Unmarshal(data, &result) != nil ||
		result.ID != model || result.Object != "model" || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}
