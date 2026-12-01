package cmd

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/orchael/desktopctl/internal/executionworkspace"
)

func TestAwaitExecutionBrokerRequiresSuccessfulStartAndConnection(t *testing.T) {
	starts, connects := 0, 0
	start := func(context.Context) error { starts++; return nil }
	connect := func(context.Context) (io.ReadWriteCloser, error) {
		connects++
		if connects == 1 {
			return nil, errors.New("socket unavailable")
		}
		conn, peer := net.Pipe()
		_ = peer.Close()
		return conn, nil
	}
	if err := awaitExecutionBroker(context.Background(), start, connect); err != nil || starts != 1 || connects != 2 {
		t.Fatalf("verified broker readiness failed: starts=%d connects=%d err=%v", starts, connects, err)
	}
	start = func(context.Context) error { return errors.New("private start error") }
	if err := awaitExecutionBroker(context.Background(), start, connect); err != executionworkspace.ErrExecutionAuthority || connects != 2 {
		t.Fatalf("failed start reached broker or leaked diagnostics: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := awaitExecutionBroker(ctx, func(context.Context) error { return nil }, func(context.Context) (io.ReadWriteCloser, error) {
		return nil, errors.New("socket unavailable")
	}); err != executionworkspace.ErrExecutionAuthority {
		t.Fatalf("missing broker allowed: %v", err)
	}
}
