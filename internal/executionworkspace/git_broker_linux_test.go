package executionworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func TestGitBrokerFencesAndDeduplicates(t *testing.T) {
	req := GitRequest{RequestID: "33333333-3333-3333-3333-333333333333", Operation: "push", TenantID: "11111111-1111-1111-1111-111111111111", LeaseID: "22222222-2222-2222-2222-222222222222", Generation: 1, WorkspaceRef: "22222222-2222-2222-2222-222222222222:1", Repository: "biokeytic-io/release-board", Branch: "crew/run-1", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	current := req
	stale := false
	calls := 0
	failed := false
	b := GitBroker{LedgerRoot: root,
		Fence: func(ctx context.Context, r GitRequest, run func(context.Context) error) error {
			if stale || r.LeaseID != current.LeaseID || r.TenantID != current.TenantID || r.Generation != current.Generation ||
				r.WorkspaceRef != current.WorkspaceRef || r.Repository != current.Repository || r.Branch != current.Branch {
				return ErrFence
			}
			return run(ctx)
		},
		Execute: func(_ context.Context, _ GitRequest) error {
			calls++
			if failed {
				return errors.New("synthetic private key diagnostic")
			}
			return nil
		},
	}
	invoke := func(r GitRequest) string {
		var input, output bytes.Buffer
		if err := json.NewEncoder(&input).Encode(r); err != nil {
			t.Fatal(err)
		}
		b.handle(context.Background(), &input, &output)
		return output.String()
	}
	for _, change := range []func(*GitRequest){
		func(r *GitRequest) { r.Repository = "biokeytic-io/other" },
		func(r *GitRequest) { r.Branch = "crew/other" },
		func(r *GitRequest) { r.TenantID = r.LeaseID },
		func(r *GitRequest) { r.Generation = 2; r.WorkspaceRef = r.LeaseID + ":2" },
	} {
		bad := req
		change(&bad)
		if invoke(bad) != "" || calls != 0 {
			t.Fatal("unauthorized request executed")
		}
	}
	first := invoke(req)
	if first == "" || invoke(req) != first || calls != 1 {
		t.Fatal("same request did not replay exactly")
	}
	conflict := req
	conflict.Operation = "fetch"
	if invoke(conflict) != "" || calls != 1 {
		t.Fatal("conflicting request identity was accepted")
	}
	stale = true
	if invoke(req) != "" || calls != 1 {
		t.Fatal("stale request replay returned success")
	}
	stale = false
	failed = true
	req.RequestID = "44444444-4444-4444-4444-444444444444"
	firstFailure, retryFailure := invoke(req), invoke(req)
	if firstFailure != "" || retryFailure != "" || calls != 2 {
		t.Fatal("uncertain request retried or leaked output")
	}
}
