package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/orchael/desktopctl/internal/executionworkspace"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use: "execution-git", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Geteuid() != 0 {
				return executionworkspace.ErrGitUnavailable
			}
			decoder := json.NewDecoder(io.LimitReader(cmd.InOrStdin(), 4096))
			decoder.DisallowUnknownFields()
			var request executionworkspace.GitRequest
			if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
				return executionworkspace.ErrGitUnavailable
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 90*time.Second)
			defer cancel()
			switch request.Operation {
			case "checkout":
				// The broker installs the checkout under the run UID. SSM
				// receives only the command status, never repository content.
				return executionworkspace.CheckoutGit(ctx, request, io.Discard, connectExecutionGitBroker)
			default:
				return executionworkspace.RunGit(ctx, request, connectExecutionGitBroker)
			}
		},
	})
}

func connectExecutionGitBroker(ctx context.Context) (io.ReadWriteCloser, error) {
	const path = "/run/desktopctl/execution-git.sock"
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		return nil, executionworkspace.ErrGitUnavailable
	}
	state, ok := info.Sys().(*syscall.Stat_t)
	if !ok || state.Uid != 0 {
		return nil, executionworkspace.ErrGitUnavailable
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, executionworkspace.ErrGitUnavailable
	}
	socket, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		_ = conn.Close()
		return nil, executionworkspace.ErrGitUnavailable
	}
	var peer *syscall.Ucred
	var peerErr error
	err = socket.Control(func(fd uintptr) {
		peer, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	deadline, _ := ctx.Deadline()
	if err != nil || peerErr != nil || peer == nil || peer.Uid != 0 || conn.SetDeadline(deadline) != nil {
		_ = conn.Close()
		return nil, executionworkspace.ErrGitUnavailable
	}
	return conn, nil
}
