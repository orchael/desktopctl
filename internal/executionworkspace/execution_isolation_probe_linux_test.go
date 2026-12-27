package executionworkspace

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestIsolationProbeRejectsMissingAndUnsafeControls(t *testing.T) {
	for _, failure := range []string{"", "ipv4", "ipv6", "sudo", "sudo-error", "access"} {
		t.Run(failure, func(t *testing.T) {
			err := runIsolationChecks(context.Background(), "1001", "1001", func(_ context.Context, path string, args ...string) (string, error) {
				switch path {
				case "/usr/sbin/iptables":
					if failure == "ipv4" {
						return "", errors.New("missing rule")
					}
				case "/usr/sbin/ip6tables":
					if failure == "ipv6" {
						return "", errors.New("missing rule")
					}
				case "/usr/bin/sudo":
					if failure == "sudo" {
						return "", nil
					}
					if failure == "sudo-error" {
						return "", errors.New("unavailable")
					}
					return "User desktop-execution is not allowed to run sudo", errors.New("denied")
				case "/usr/sbin/runuser":
					script := strings.Join(args, " ")
					for _, must := range []string{"desktop-execution", "169.254.169.254", "fd00:ec2::254", "/run/desktopctl", "execution-authority.json"} {
						if !strings.Contains(script, must) {
							t.Fatalf("missing probe for %s", must)
						}
					}
					if failure == "access" {
						return "", errors.New("run UID reached protected resource")
					}
					return "isolated", nil
				default:
					t.Fatal("unexpected probe")
				}
				return "", nil
			})
			if (failure == "") != (err == nil) {
				t.Fatalf("isolation result=%v", err)
			}
		})
	}
}
