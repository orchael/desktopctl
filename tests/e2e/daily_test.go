package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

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
