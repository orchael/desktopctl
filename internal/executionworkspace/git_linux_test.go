package executionworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
)

func TestProtectedGitRejectsMalformedScope(t *testing.T) {
	valid := GitRequest{RequestID: "33333333-3333-3333-3333-333333333333", Operation: "push", TenantID: "11111111-1111-1111-1111-111111111111", LeaseID: "22222222-2222-2222-2222-222222222222", Generation: 1, WorkspaceRef: "22222222-2222-2222-2222-222222222222:1", Repository: "biokeytic-io/release-board", Branch: "crew/run-1", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	for _, mutate := range []func(*GitRequest){
		func(r *GitRequest) { r.Generation++ },
		func(r *GitRequest) { r.Repository = "git@github.com:other/repo" },
		func(r *GitRequest) { r.Branch = "main" },
		func(r *GitRequest) { r.Branch = "crew/a:refs/heads/main" },
	} {
		bad := valid
		mutate(&bad)
		if err := RunGit(context.Background(), bad, func(context.Context) (io.ReadWriteCloser, error) {
			t.Fatal("invalid request reached broker")
			return nil, nil
		}); !errors.Is(err, ErrFence) {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestProtectedGitVerifiesReceiptAndSanitizesFailure(t *testing.T) {
	request := GitRequest{RequestID: "33333333-3333-3333-3333-333333333333", Operation: "push", TenantID: "11111111-1111-1111-1111-111111111111", LeaseID: "22222222-2222-2222-2222-222222222222", Generation: 1, WorkspaceRef: "22222222-2222-2222-2222-222222222222:1", Repository: "biokeytic-io/release-board", Branch: "crew/run-1", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	for _, scenario := range []string{"valid", "stale", "other tenant", "other repository", "other branch", "credential field"} {
		t.Run(scenario, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			go func() {
				defer server.Close()
				var received GitRequest
				if json.NewDecoder(server).Decode(&received) != nil || received != request {
					return
				}
				receipt := struct {
					GitRequest
					Version    int    `json:"version"`
					Completed  bool   `json:"completed"`
					Credential string `json:"credential,omitempty"`
				}{GitRequest: received, Version: 1, Completed: true}
				switch scenario {
				case "stale":
					receipt.Generation++
				case "other tenant":
					receipt.TenantID = received.LeaseID
				case "other repository":
					receipt.Repository = "biokeytic-io/other"
				case "other branch":
					receipt.Branch = "crew/other"
				case "credential field":
					receipt.Credential = "synthetic-private-key"
				}
				_ = json.NewEncoder(server).Encode(receipt)
			}()
			err := RunGit(context.Background(), request, func(context.Context) (io.ReadWriteCloser, error) { return client, nil })
			if scenario == "valid" && err != nil {
				t.Fatal(err)
			}
			if scenario != "valid" && err != ErrGitUnavailable {
				t.Fatal("expected sanitized failure")
			}
		})
	}
	if err := RunGit(context.Background(), request, func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("synthetic-private-key") }); err != ErrGitUnavailable {
		t.Fatal("expected sanitized connection error")
	}
}
