package executionworkspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// GitFence must authenticate the dispatch and hold the authoritative lease
// fence until the callback returns. A read-only lease lookup cannot supply it.
type GitFence func(context.Context, GitRequest, func(context.Context) error) error

// GitExecute runs in the isolated credential context. It receives selectors
// only. It must never run Git against configuration writable by the run user.
type GitExecute func(context.Context, GitRequest) error

type GitBroker struct {
	TransportUID uint32
	LedgerRoot   string
	Fence        GitFence
	Execute      GitExecute
}

type gitReceipt struct {
	GitRequest
	Version   int  `json:"version"`
	Completed bool `json:"completed"`
}

// ServeConn processes one authenticated Unix connection. Failures deliberately
// produce no receipt or diagnostics on the wire.
func (b GitBroker) ServeConn(ctx context.Context, conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()
	raw, err := conn.SyscallConn()
	if err != nil {
		return
	}
	var peer *syscall.Ucred
	var peerErr error
	if raw.Control(func(fd uintptr) {
		peer, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}) != nil || peerErr != nil || peer == nil || peer.Uid != b.TransportUID {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return
	}
	b.handle(ctx, conn, conn)
}

func (b GitBroker) handle(ctx context.Context, input io.Reader, output io.Writer) {
	if b.Fence == nil || b.Execute == nil {
		return
	}
	raw, err := bufio.NewReader(io.LimitReader(input, 4097)).ReadBytes('\n')
	if err != nil || len(raw) > 4096 {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var request GitRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || !request.valid() {
		return
	}

	completed := false
	if b.Fence(ctx, request, func(held context.Context) error {
		err := b.executeOnce(held, request)
		completed = err == nil
		return err
	}) != nil || !completed {
		return
	}
	_ = json.NewEncoder(output).Encode(gitReceipt{GitRequest: request, Version: 1, Completed: true})
}

func (b GitBroker) executeOnce(ctx context.Context, request GitRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(b.LedgerRoot)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return ErrGitUnavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return ErrGitUnavailable
	}
	ledger := filepath.Join(b.LedgerRoot, request.RequestID)
	if err := os.Mkdir(ledger, 0700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return ErrGitUnavailable
		}
		// A pending or uncertain operation is never rerun, even on process restart.
		data, err := os.ReadFile(filepath.Join(ledger, "completed.json"))
		var prior GitRequest
		if err != nil || json.Unmarshal(data, &prior) != nil || prior != request {
			return ErrGitUnavailable
		}
		return nil
	}
	if err := syncGitDirectory(b.LedgerRoot); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.Execute(ctx, request); err != nil {
		return ErrGitUnavailable
	}
	file, err := os.CreateTemp(ledger, ".completed-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writeErr := json.NewEncoder(file).Encode(request)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(ledger, "completed.json")); err != nil {
		return err
	}
	return syncGitDirectory(ledger)
}

func syncGitDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}
