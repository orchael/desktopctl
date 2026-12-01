package executionworkspace

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// ListenGitBroker binds a socket in a private directory owned by the broker.
// A pre-existing socket is left alone so a second broker cannot replace it.
func ListenGitBroker(ctx context.Context, path string, broker GitBroker) error {
	if broker.Fence == nil || broker.Execute == nil || broker.TransportUID != uint32(os.Geteuid()) {
		return ErrGitUnavailable
	}
	info, err := os.Lstat(filepath.Dir(path))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return ErrGitUnavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return ErrGitUnavailable
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(path, 0600); err != nil {
		return ErrGitUnavailable
	}
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return ctx.Err()
			}
			return ErrGitUnavailable
		}
		broker.ServeConn(ctx, conn)
	}
}

// ListenStagedGitBroker supplies the real fetch/push executor to the listener.
// The caller must provide a trusted fence and a private, provisioned stage.
func ListenStagedGitBroker(ctx context.Context, socket, ledger, stageRoot, region string, client ExecutionSecrets, fence GitFence) error {
	if os.Geteuid() != 0 || client == nil || fence == nil {
		return ErrGitUnavailable
	}
	return ListenGitBroker(ctx, socket, GitBroker{
		TransportUID: 0, LedgerRoot: ledger, Fence: fence,
		Export: func(ctx context.Context, request GitRequest, output io.Writer) error {
			return fetchStagedCheckout(ctx, client, region, stageRoot, request, output)
		},
		Prepare: prepareProtectedCheckout,
		Import: func(ctx context.Context, request GitRequest, input io.Reader) error {
			stage, err := protectedGitStage(stageRoot, request)
			if err != nil {
				return err
			}
			return ImportStagedCommit(ctx, stage, request.Revision, input)
		},
		Execute: func(ctx context.Context, request GitRequest) error {
			if request.Operation == "push" || request.Operation == "push_verified" {
				return pushProtectedCheckout(ctx, client, region, stageRoot, request)
			}
			return ExecuteStagedGit(ctx, client, region, stageRoot, request)
		},
	})
}
