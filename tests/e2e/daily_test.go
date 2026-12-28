package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/orchael/desktopctl/internal/health"
	"github.com/orchael/desktopctl/internal/store"
)

func TestDailyLifecycleUsesOwnedFixtureAndChecksEFSPersistence(t *testing.T) {
	for _, missingMarker := range []bool{false, true} {
		s, fixture := fixture(t)
		s.Config, s.SSHKey = "fixture.yaml", "fixture.key"
		fixture.d.State = store.StateReady
		fixture.d.SSHTarget = "ubuntu@fixture.example.com"
		var operations []string
		c := &cli{binary: "desktopctl", state: s, exec: func(_ context.Context, program string, args []string, _ []byte) ([]byte, error) {
			if program == "ssh" {
				command := args[len(args)-1]
				if strings.Contains(command, "cat --") {
					if missingMarker {
						return []byte("wrong"), nil
					}
					return []byte(s.RunID), nil
				}
				return nil, nil
			}
			if program != "desktopctl" {
				return nil, errors.New("unexpected executable")
			}
			switch args[0] {
			case "status":
				return json.Marshal(fixture.d)
			case "stop":
				operations = append(operations, "stop")
				fixture.d.State = store.StateStopped
			case "start":
				operations = append(operations, "start")
				fixture.d.State = store.StateReady
			case "park":
				if !strings.Contains(strings.Join(args, " "), "--force") {
					return nil, errors.New("park lacked explicit force")
				}
				operations = append(operations, "park")
				fixture.d.State = store.StateParked
			case "unpark":
				operations = append(operations, "unpark")
				fixture.d.State = store.StateReady
			default:
				return nil, errors.New("unexpected desktopctl command")
			}
			return []byte("ok"), nil
		}}
		err := dailyLifecycle(context.Background(), c, fixture.d.SSHTarget)
		if missingMarker {
			if err == nil || !strings.Contains(err.Error(), "EFS marker") || !reflect.DeepEqual(operations, []string{"stop", "start"}) {
				t.Fatalf("missing EFS marker was not caught before park: ops=%v err=%v", operations, err)
			}
		} else if err != nil || !reflect.DeepEqual(operations, []string{"stop", "start", "park", "unpark"}) {
			t.Fatalf("lifecycle ops=%v err=%v", operations, err)
		}
	}
}

func TestDailyMarkerWaitsForRestoredSSHAndUsesInstanceHostKey(t *testing.T) {
	s, fixture := fixture(t)
	fixture.d.InstanceID = "i-replacement"
	fixture.d.SSHTarget = "ubuntu@fixture.example.com"
	attempts := 0
	c := &cli{binary: "desktopctl", state: s, exec: func(_ context.Context, program string, args []string, _ []byte) ([]byte, error) {
		if program == "desktopctl" && args[0] == "status" {
			return json.Marshal(fixture.d)
		}
		if program != "ssh" || !strings.Contains(strings.Join(args, " "), "HostKeyAlias=i-replacement") {
			t.Fatalf("restored SSH host key not bound to instance: %s %v", program, args)
		}
		attempts++
		if attempts < 3 {
			return nil, errors.New("SSH or EFS not ready")
		}
		return []byte(s.RunID), nil
	}}
	if err := checkDailyMarkerWithInterval(context.Background(), c, "/workspace/.desktopctl-smoke-"+s.RunID, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if attempts != 3 {
		t.Fatalf("readiness attempts = %d", attempts)
	}
}

func TestDailyDoctorRejectsFailedJSONAndRetries(t *testing.T) {
	s, _ := fixture(t)
	attempts := 0
	c := &cli{binary: "desktopctl", state: s, exec: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, error) {
		if args[0] != "doctor" {
			t.Fatalf("unexpected command: %v", args)
		}
		attempts++
		return json.Marshal(health.Report{
			DesktopID: s.DesktopID,
			Checks:    []health.CheckResult{{Name: "novnc-https", Status: health.StatusFail}},
			Passed:    false,
		})
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := checkDailyDoctor(ctx, c, time.Millisecond); err == nil || attempts < 2 {
		t.Fatalf("failed doctor report was accepted: attempts=%d err=%v", attempts, err)
	}
}

func TestDailyComponentsChecksDoctorBeforeAgentTunnels(t *testing.T) {
	s, _ := fixture(t)
	var calls []string
	stop := errors.New("stop after doctor")
	c := &cli{binary: "desktopctl", state: s, exec: func(_ context.Context, _ string, args []string, _ []byte) ([]byte, error) {
		calls = append(calls, args[0])
		if args[0] == "doctor" {
			return json.Marshal(health.Report{DesktopID: s.DesktopID, Passed: true, Checks: []health.CheckResult{{Name: "ssh-port", Status: health.StatusPass}}})
		}
		return nil, stop
	}}
	if err := dailyComponents(context.Background(), c, "ubuntu@fixture.example.com"); !errors.Is(err, stop) {
		t.Fatalf("unexpected result: %v", err)
	}
	if !reflect.DeepEqual(calls, []string{"doctor", "version"}) {
		t.Fatalf("doctor did not establish SSH trust first: %v", calls)
	}
}

func TestDailyRemoteFailureOnlyReturnsSafeLabels(t *testing.T) {
	if got := dailyRemoteFailure([]byte("FAIL pilot-tools\n")); got != "pilot-tools" {
		t.Fatalf("safe label = %q", got)
	}
	for _, output := range []string{"FAIL pilot-tools token=secret", "FAIL unknown-step", "provider secret"} {
		if got := dailyRemoteFailure([]byte(output)); got != "" {
			t.Fatalf("unsafe remote output exposed as %q", got)
		}
	}
}
