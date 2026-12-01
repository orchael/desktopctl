package executionworkspace

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type providerRoundTrip func(*http.Request) (*http.Response, error)

func (f providerRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProviderCapability(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	workspace := Request{
		LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1,
		Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40),
	}
	_, err := Apply(ctx, root, "prepare", workspace, func(_ context.Context, path, _, _ string) error {
		return os.MkdirAll(path, 0700)
	})
	if err != nil {
		t.Fatal(err)
	}
	const model = "fixture-model"
	for _, test := range []struct {
		name, secret, body string
		status             int
		deny, stale        bool
		fetches, calls     int
		ok                 bool
	}{
		{name: "denied peer or expired lease", deny: true},
		{name: "stale workspace", stale: true},
		{name: "missing provider key", secret: `{"GITHUB_TOKEN":"ignored"}`, fetches: 1},
		{name: "expired provider key", secret: `{"OPENAI_API_KEY":"fixture-key"}`, status: 401, fetches: 1, calls: 1},
		{name: "redirect denied", secret: `{"OPENAI_API_KEY":"fixture-key"}`, status: 302, fetches: 1, calls: 1},
		{name: "wrong model", secret: `{"OPENAI_API_KEY":"fixture-key"}`, status: 200,
			body: `{"object":"model","id":"other"}`, fetches: 1, calls: 1},
		{name: "recovery with current key", secret: `{"OPENAI_API_KEY":"fixture-rotated","AWS_SECRET_ACCESS_KEY":"ignored"}`,
			status: 200, body: `{"object":"model","id":"fixture-model"}`, fetches: 1, calls: 1, ok: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fetches, calls := 0, 0
			p := providerCapability{
				workspaceRoot: root, hostConfig: []byte(hostFixture),
				secrets: gitSecretFixture(func(input *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
					fetches++
					if aws.ToString(input.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/agents" ||
						aws.ToString(input.VersionStage) != "AWSCURRENT" {
						t.Fatal("incorrect secret selection")
					}
					return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(test.secret)}, nil
				}),
				fence: func(ctx context.Context, request Request, requestedModel string, run func(context.Context) error) error {
					if requestedModel != model || request.LeaseID != workspace.LeaseID || test.deny {
						return ErrFence
					}
					return run(ctx)
				},
				transport: providerRoundTrip(func(req *http.Request) (*http.Response, error) {
					calls++
					expected := "Bearer fixture-key"
					if test.ok {
						expected = "Bearer fixture-rotated"
					}
					if req.URL.String() != "https://api.openai.com/v1/models/fixture-model" || req.Method != http.MethodGet ||
						req.Header.Get("Authorization") != expected || len(req.Header) != 1 || req.Body != nil {
						t.Fatal("unexpected outbound provider request")
					}
					return &http.Response{StatusCode: test.status, Body: io.NopCloser(strings.NewReader(test.body))}, nil
				}),
			}
			request := workspace
			if test.stale {
				request.Generation++
			}
			err := p.verify(ctx, request, model)
			if (err == nil) != test.ok || (err != nil && err != ErrBridgeWorkUnavailable) ||
				fetches != test.fetches || calls != test.calls {
				t.Fatalf("unexpected result %v, fetches=%d, calls=%d", err, fetches, calls)
			}
		})
	}
}
