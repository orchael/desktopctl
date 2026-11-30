package executionworkspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	var expired atomic.Bool
	broker := GitBroker{
		TransportUID: uint32(os.Geteuid()),
		LedgerRoot:   root,
		Fence: func(ctx context.Context, _ GitRequest, perform func(context.Context) error) error {
			if expired.Load() {
				return ErrFence
			}
			return perform(ctx)
		},
		Execute: func(context.Context, GitRequest) error { return nil },
	}
	var imports atomic.Int32
	broker.Import = func(_ context.Context, _ GitRequest, input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil || string(data) != "fixture bundle" {
			return ErrGitUnavailable
		}
		imports.Add(1)
		return nil
	}
	broker.Export = func(_ context.Context, _ GitRequest, output io.Writer) error {
		_, err := io.WriteString(output, "credential-free fixture bundle")
		return err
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
	importRequest := req
	importRequest.RequestID = "44444444-4444-4444-4444-444444444444"
	importRequest.Operation = "import"
	importRequest.BundleBytes = int64(len("fixture bundle"))
	importRequest.BundleSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("fixture bundle")))
	if err := ImportGit(ctx, importRequest, strings.NewReader("wrong__ bundle"), connect); err != ErrGitUnavailable {
		t.Fatal("invalid bundle digest admitted")
	}
	if err := ImportGit(ctx, importRequest, strings.NewReader("fixture bundle"), connect); err != nil {
		t.Fatal(err)
	}
	if err := ImportGit(ctx, importRequest, strings.NewReader("fixture bundle"), connect); err != nil {
		t.Fatal(err)
	}
	if imports.Load() != 1 {
		t.Fatal("bundle replay executed twice")
	}
	checkoutRequest := req
	checkoutRequest.RequestID = "55555555-5555-5555-5555-555555555555"
	checkoutRequest.Operation = "checkout"
	for range 2 {
		var checkout bytes.Buffer
		if err := CheckoutGit(ctx, checkoutRequest, &checkout, connect); err != nil {
			t.Fatal(err)
		}
		if checkout.String() != "credential-free fixture bundle" {
			t.Fatal("unexpected checkout payload")
		}
	}
	expired.Store(true)
	var denied bytes.Buffer
	if err := CheckoutGit(ctx, checkoutRequest, &denied, connect); err != ErrGitUnavailable || denied.Len() != 0 {
		t.Fatal("expired fence returned checkout bytes")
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
