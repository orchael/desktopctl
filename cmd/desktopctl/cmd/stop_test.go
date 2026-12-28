package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orchael/desktopctl/internal/store"
)

func TestCanStopDesktop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state store.LifecycleState
		phase string
		retry bool
		want  bool
	}{
		{name: "ready", state: store.StateReady, want: true},
		{name: "unhealthy", state: store.StateUnhealthy, want: true},
		{name: "failed unpark", state: store.StateFailed, phase: "unpark", want: true},
		{name: "failed unpark after prior stop", state: store.StateFailed, phase: "unpark", retry: true, want: true},
		{name: "failed stop needs retry", state: store.StateFailed, phase: "stop"},
		{name: "failed stop retry", state: store.StateFailed, phase: "stop", retry: true, want: true},
		{name: "other failure", state: store.StateFailed, phase: "create"},
		{name: "restoring", state: store.StateRestoring},
		{name: "stopped", state: store.StateStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &store.Desktop{State: tc.state, FailurePhase: tc.phase}
			if got := canStopDesktop(d, tc.retry); got != tc.want {
				t.Fatalf("canStopDesktop(%s, %q, retry=%t) = %t, want %t", tc.state, tc.phase, tc.retry, got, tc.want)
			}
		})
	}
}

func TestFailedUnparkStopRetryRetainsFailure(t *testing.T) {
	for _, tc := range []struct {
		state store.LifecycleState
		retry bool
		want  bool
	}{
		{state: store.StateFailed, want: true},
		{state: store.StateStopping},
		{state: store.StateStopping, retry: true, want: true},
		{state: store.StateStopped, retry: true},
	} {
		d := &store.Desktop{State: tc.state, FailurePhase: "unpark"}
		if got := isFailedUnparkStop(d, tc.retry); got != tc.want {
			t.Fatalf("isFailedUnparkStop(%s, retry=%t) = %t, want %t", tc.state, tc.retry, got, tc.want)
		}
	}
}

func TestCompleteFailedUnparkStopPreservesRetry(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop failed", true: "stop succeeded"}[stopped], func(t *testing.T) {
			ctx := context.Background()
			s := store.NewInMemoryStore()
			const id = "d-0123abcd"
			const failure = "unpark bootstrap failed: inspect cloud-init"
			if err := s.Create(ctx, &store.Desktop{
				DesktopID: id, State: store.StateFailed, FailurePhase: "unpark", FailureMsg: failure,
				InstanceID: "i-123", WorkspaceMode: "efs",
			}); err != nil {
				t.Fatal(err)
			}
			observed, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			_, token, err := claimLifecycleOwner(ctx, s, observed, store.StateStopping)
			if err != nil {
				t.Fatal(err)
			}
			if err := completeFailedUnparkStop(ctx, s, id, "stale-token", stopped); !errors.Is(err, store.ErrStateConflict) {
				t.Fatalf("stale stop completion = %v, want state conflict", err)
			}
			if err := completeFailedUnparkStop(ctx, s, id, token, stopped); err != nil {
				t.Fatal(err)
			}
			d, err := s.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if d.State != store.StateFailed || d.FailurePhase != "unpark" || d.FailureMsg != failure ||
				d.LifecycleOperationToken != "" || !shouldReplaceFailedUnparkInstance(d) {
				t.Fatalf("failed unpark was not retained for retry: %+v", d)
			}
			if stopped {
				if d.StopReason != store.StopReasonUserRequest {
					t.Fatalf("stop reason = %q", d.StopReason)
				}
				if _, err := time.Parse(time.RFC3339, d.StoppedAt); err != nil {
					t.Fatalf("stopped time = %q: %v", d.StoppedAt, err)
				}
			} else if d.StopReason != "" || d.StoppedAt != "" {
				t.Fatalf("failed stop recorded a successful stop: %+v", d)
			}
		})
	}
}
