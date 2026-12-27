package executionworkspace

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

func TestFreshExecutionProviderSession(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("fixture must run under a non-root Unix peer")
	}
	root := filepath.Join(t.TempDir(), "state")
	// A shorter socket root keeps the pathname below Linux sun_path limits.
	sockets, err := os.MkdirTemp("", "provider59-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(sockets) })
	workspace := Request{
		LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1,
		Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err = Apply(ctx, root, "prepare", workspace, func(_ context.Context, path, _, _ string) error { return os.Mkdir(path, 0700) })
	if err != nil {
		t.Fatal(err)
	}
	binding := CodexProviderBinding{Workspace: workspace, WorkspaceID: "22222222-2222-2222-2222-222222222222", RunUID: uint32(os.Geteuid()), Model: "fixture-model"}
	completedText := strings.Replace(fixtureCodexOutput, `{"type":"message"}`, `{"type":"message","content":[{"type":"output_text","text":"OK"}]}`, 1)
	for _, test := range []struct {
		name                                                 string
		noFence, noAdapter, denied, failedPreflight, revoked bool
	}{
		{name: "missing fence", noFence: true},
		{name: "missing Bridge adapter", noAdapter: true},
		{name: "authority denied", denied: true},
		{name: "failed inference preflight", failedPreflight: true},
		{name: "startup and normal teardown"},
		{name: "revocation drains active inference", revoked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			providerStarted := make(chan struct{})
			providerStopped := make(chan struct{})
			var revoke context.CancelFunc
			adapterRan := false
			factoryCalls := 0
			relay := codexProviderRelay{binding: binding, capability: providerCapability{workspaceRoot: root, hostConfig: []byte(hostFixture)}}
			relay.fence = func(ctx context.Context, actual CodexProviderBinding, run func(context.Context) error) error {
				if actual != binding {
					t.Fatal("binding changed")
				}
				if test.denied {
					return ErrFence
				}
				held, cancel := context.WithCancel(ctx)
				defer cancel()
				revoke = cancel
				result := run(held)
				entries, err := os.ReadDir(sockets)
				if err != nil || len(entries) != 0 {
					t.Fatal("socket still published when fence returned")
				}
				if test.revoked {
					select {
					case <-providerStopped:
					default:
						t.Fatal("provider effect was not drained before releasing the fence")
					}
				}
				return result
			}
			if test.noFence {
				relay.fence = nil
			}
			relay.capability.transport = providerRoundTrip(func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if !strings.Contains(string(body), "Reply with OK.") && test.revoked {
					close(providerStarted)
					<-req.Context().Done()
					close(providerStopped)
					return nil, req.Context().Err()
				}
				status := http.StatusOK
				if test.failedPreflight {
					status = http.StatusUnauthorized
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(completedText))}, nil
			})
			adapter := CodexProviderAdapter(func(ctx context.Context, path string) error {
				adapterRan = true
				stat, err := os.Lstat(path)
				if err != nil || stat.Mode()&os.ModeSocket == 0 || stat.Mode().Perm() != 0600 {
					t.Fatal("provider socket permissions are not restricted")
				}
				dir, err := os.Lstat(filepath.Dir(path))
				if err != nil || dir.Mode().Perm() != 0711 {
					t.Fatal("provider socket directory is writable by the workload")
				}
				transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", path)
				}}
				defer transport.CloseIdleConnections()
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local/v1/responses", strings.NewReader(fixtureCodexInput))
				if err != nil {
					return err
				}
				if test.revoked {
					go func() {
						select {
						case <-providerStarted:
							revoke()
						case <-ctx.Done():
						}
					}()
				}
				response, err := transport.RoundTrip(request)
				if test.revoked && ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					return err
				}
				defer func() { _ = response.Body.Close() }()
				data, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != 200 || string(data) != completedText {
					t.Fatal("inference did not pass through the scoped socket")
				}
				return nil
			})
			if test.noAdapter {
				adapter = nil
			}
			err := runFreshExecutionProvider(ctx, sockets, relay, adapter, func(_ context.Context, region string) (ExecutionSecrets, error) {
				factoryCalls++
				if region != "us-east-1" {
					t.Fatal("unexpected secret region")
				}
				return gitSecretFixture(func(input *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
					if aws.ToString(input.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/agents" ||
						aws.ToString(input.VersionStage) != "AWSCURRENT" {
						t.Error("unexpected agent secret")
					}
					return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"OPENAI_API_KEY":"fixture-key"}`)}, nil
				}), nil
			}, func(string) error { return nil })
			wantAdapter := !test.noFence && !test.noAdapter && !test.denied && !test.failedPreflight
			wantSuccess := wantAdapter && !test.revoked
			if (err == nil) != wantSuccess || (err != nil && !errors.Is(err, ErrBridgeWorkUnavailable)) ||
				adapterRan != wantAdapter || (factoryCalls > 0) != (wantAdapter || test.failedPreflight) {
				t.Fatalf("unexpected startup result %v, adapter=%t, secret factory calls=%d", err, adapterRan, factoryCalls)
			}
		})
	}
}
