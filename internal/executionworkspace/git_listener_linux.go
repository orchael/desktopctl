package executionworkspace

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ListenGitBroker binds a socket in a private directory owned by the broker.
// A broker lock prevents concurrent starts. A stale socket can be recovered
// only after confirming that no listener is accepting connections.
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
	fd, err := syscall.Open(path+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return ErrGitUnavailable
	}
	lock := os.NewFile(uintptr(fd), path+".lock")
	defer func() { _ = lock.Close() }()
	lockInfo, err := lock.Stat()
	if err != nil {
		return ErrGitUnavailable
	}
	lockStat, ok := lockInfo.Sys().(*syscall.Stat_t)
	if !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0600 ||
		!ok || lockStat.Uid != uint32(os.Geteuid()) ||
		syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return ErrGitUnavailable
	}
	if existing, err := os.Lstat(path); err == nil {
		owner, ok := existing.Sys().(*syscall.Stat_t)
		if !ok || existing.Mode()&os.ModeSocket == 0 || existing.Mode().Perm() != 0600 || owner.Uid != uint32(os.Geteuid()) {
			return ErrGitUnavailable
		}
		conn, dialErr := net.DialTimeout("unix", path, 200*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return ErrGitUnavailable
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) || os.Remove(path) != nil {
			return ErrGitUnavailable
		}
	} else if !errors.Is(err, os.ErrNotExist) {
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
