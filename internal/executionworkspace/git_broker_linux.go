package executionworkspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	Import       func(context.Context, GitRequest, io.Reader) error
	Export       func(context.Context, GitRequest, io.Writer) error
	Prepare      func(context.Context, GitRequest, io.Reader) error
}

type gitReceipt struct {
	GitRequest
	Version      int    `json:"version"`
	Completed    bool   `json:"completed"`
	ExportBytes  int64  `json:"exportBytes,omitempty"`
	ExportDigest string `json:"exportSha256,omitempty"`
}

// ServeConn processes one authenticated Unix connection. Failures deliberately
// produce no receipt or diagnostics on the wire.
func (b GitBroker) ServeConn(ctx context.Context, conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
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
	if b.Fence == nil || b.Execute == nil || !b.privateLedger() {
		return
	}
	buffer := bufio.NewReader(input)
	header := bufio.NewReader(io.LimitReader(buffer, 4097))
	raw, err := header.ReadBytes('\n')
	body := io.MultiReader(header, buffer)
	if err != nil || len(raw) > 4096 {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var request GitRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || !request.valid() {
		return
	}

	if request.Operation == "checkout" {
		b.checkout(ctx, request, output)
		return
	}

	completed := false
	if b.Fence(ctx, request, func(held context.Context) error {
		execute := b.Execute
		if request.Operation == "import" {
			if b.Import == nil {
				return ErrGitUnavailable
			}
			// A client streams exactly BundleBytes, including on a retry.
			transfer, err := os.CreateTemp(b.LedgerRoot, ".bundle-")
			if err != nil {
				return ErrGitUnavailable
			}
			defer func() { _ = transfer.Close(); _ = os.Remove(transfer.Name()) }()
			digest := sha256.New()
			if _, err := io.CopyN(io.MultiWriter(transfer, digest), body, request.BundleBytes); err != nil || hex.EncodeToString(digest.Sum(nil)) != request.BundleSHA256 {
				return ErrGitUnavailable
			}
			if _, err := transfer.Seek(0, io.SeekStart); err != nil {
				return ErrGitUnavailable
			}
			execute = func(ctx context.Context, req GitRequest) error {
				return b.Import(ctx, req, transfer)
			}

		}
		err := b.executeOnce(held, request, execute)
		completed = err == nil
		return err
	}) != nil || !completed {
		return
	}
	_ = json.NewEncoder(output).Encode(gitReceipt{GitRequest: request, Version: 1, Completed: true})
}

func (b GitBroker) executeOnce(ctx context.Context, request GitRequest, execute GitExecute) error {
	if err := ctx.Err(); err != nil {
		return err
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
	if err := execute(ctx, request); err != nil {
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

func (b GitBroker) privateLedger() bool {
	info, err := os.Lstat(b.LedgerRoot)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return false
	}
	return true
}

// checkout writes the bundle only while the authoritative fence is held.
func (b GitBroker) checkout(ctx context.Context, request GitRequest, output io.Writer) {
	if b.Export == nil {
		return
	}
	err := b.Fence(ctx, request, func(held context.Context) error {
		if err := held.Err(); err != nil {
			return err
		}
		bundle, err := os.CreateTemp(b.LedgerRoot, ".checkout-")
		if err != nil {
			return ErrGitUnavailable
		}
		defer func() { _ = bundle.Close() }()
		if os.Remove(bundle.Name()) != nil {
			return ErrGitUnavailable
		}
		digest := sha256.New()
		writer := &checkoutWriter{target: io.MultiWriter(bundle, digest), remaining: maxExecutionBundle}
		if err := b.Export(held, request, writer); err != nil || writer.remaining == maxExecutionBundle {
			return ErrGitUnavailable
		}
		if _, err := bundle.Seek(0, io.SeekStart); err != nil {
			return ErrGitUnavailable
		}
		if err := b.executeOnce(held, request, func(ctx context.Context, req GitRequest) error {
			if b.Prepare == nil {
				return nil
			}
			return b.Prepare(ctx, req, bundle)
		}); err != nil {
			return err
		}
		if _, err := bundle.Seek(0, io.SeekStart); err != nil {
			return ErrGitUnavailable
		}
		if err := held.Err(); err != nil {
			return err
		}
		receipt := gitReceipt{GitRequest: request, Version: 1, ExportBytes: maxExecutionBundle - writer.remaining, ExportDigest: hex.EncodeToString(digest.Sum(nil))}
		if err := json.NewEncoder(output).Encode(receipt); err != nil {
			return ErrGitUnavailable
		}
		if _, err := io.CopyN(output, bundle, receipt.ExportBytes); err != nil {
			return ErrGitUnavailable
		}
		return nil
	})
	if err == nil && ctx.Err() == nil {
		_ = json.NewEncoder(output).Encode(gitReceipt{GitRequest: request, Version: 1, Completed: true})
	}
}

type checkoutWriter struct {
	target    io.Writer
	remaining int64
}

func (w *checkoutWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, ErrGitUnavailable
	}
	n, err := w.target.Write(p)
	w.remaining -= int64(n)
	return n, err
}
