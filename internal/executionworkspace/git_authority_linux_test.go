package executionworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type authorityTransport func(*http.Request) (*http.Response, error)

func (f authorityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHostFenceLostResponses(t *testing.T) {
	request := GitRequest{
		RequestID: "33333333-3333-4333-8333-333333333333", Operation: "push_verified",
		TenantID: "11111111-1111-4111-8111-111111111111", LeaseID: "22222222-2222-4222-8222-222222222222",
		Generation: 1, WorkspaceRef: "22222222-2222-4222-8222-222222222222:1",
		Repository: "biokeytic-io/release-board", Branch: "crew/run", Revision: strings.Repeat("a", 40),
	}
	for _, lostBegin := range []bool{false, true} {
		var actions []string
		var attempt, digest string
		cfg := HostAuthorityConfig{Origin: "https://desktops.example.test", InstanceID: "i-12345678901234567", Token: strings.Repeat("a", 43)}
		fence, err := DesktopsHostFence(cfg, authorityTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/api/worker/jobs" || r.Header.Get("Authorization") != "Bearer "+cfg.Token {
				t.Fatal("unbound host request")
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["id"] != request.RequestID || body["instanceId"] != cfg.InstanceID {
				t.Fatal("wrong request target")
			}
			if attempt == "" {
				attempt = body["workerId"]
				digest = body["commandDigest"]
			}
			if attempt != body["workerId"] || digest != body["commandDigest"] || len(digest) != 64 {
				t.Fatal("attempt was not stable")
			}
			if body["action"] == "executionGitHostFinish" {
				if body["providerHead"] != request.Revision {
					t.Fatal("verified finish lost provider head")
				}
			} else if body["providerHead"] != "" {
				t.Fatal("begin advertised a provider result")
			}
			actions = append(actions, body["action"])
			if (lostBegin && len(actions) == 1) || (!lostBegin && len(actions) == 2) {
				return nil, errors.New("fixture lost response")
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"accepted":true}`))}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		effects := 0
		err = fence(context.Background(), request, func(context.Context) error { effects++; return nil })
		if lostBegin {
			if err != ErrFence || effects != 0 || len(actions) != 1 {
				t.Fatal("lost begin was retried or ran an effect")
			}
		} else if err != nil || effects != 1 || strings.Join(actions, ",") != "executionGitHostBegin,executionGitHostFinish,executionGitHostFinish" {
			t.Fatal("lost finish did not retry only completion")
		}
	}
}
