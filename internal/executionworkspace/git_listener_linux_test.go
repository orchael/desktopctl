package executionworkspace

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGitBrokerUnixListener(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "broker.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	broker := GitBroker{
		TransportUID: uint32(os.Geteuid()),
		LedgerRoot:   root,
		Fence: func(ctx context.Context, _ GitRequest, perform func(context.Context) error) error {
			return perform(ctx)
		},
		Execute: func(context.Context, GitRequest) error { return nil },
	}
	result := make(chan error, 1)
	go func() { result <- ListenGitBroker(ctx, path, broker) }()
	connect := func(ctx context.Context) (io.ReadWriteCloser, error) {
		for {
			c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
			if err == nil {
				return c, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
	}
	req := GitRequest{RequestID: "33333333-3333-3333-3333-333333333333", Operation: "fetch", TenantID: "11111111-1111-1111-1111-111111111111", LeaseID: "22222222-2222-2222-2222-222222222222", Generation: 1, WorkspaceRef: "22222222-2222-2222-2222-222222222222:1", Repository: "biokeytic-io/release-board", Branch: "crew/run-1", Revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if err := RunGit(ctx, req, connect); err != nil {
		t.Fatal(err)
	}
	if err := RunGit(ctx, req, connect); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("socket is not private")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
