package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCreateExecutionBootstrapSelection(t *testing.T) {
	cmd := &cobra.Command{}
	var preview bytes.Buffer
	cmd.SetOut(&preview)
	if handled, err := handleCreateBootstrapProfile(cmd, "standard", false, "", "", ""); handled || err != nil {
		t.Fatal("standard create was intercepted")
	}
	if handled, err := handleCreateBootstrapProfile(cmd, "execution-v1", false, "dev", "us-east-1", "biokeytic-io"); !handled || err != errExecutionLauncherUnavailable || preview.Len() != 0 {
		t.Fatal("unverified execution launch did not fail before provisioning")
	}
	if handled, err := handleCreateBootstrapProfile(cmd, "execution-v1", true, "dev", "us-east-1", "biokeytic-io"); !handled || err != nil {
		t.Fatalf("execution preview failed: %v", err)
	}
	for _, expected := range []string{
		"User=desktop-execution", "NoNewPrivileges=yes", "CapabilityBoundingSet=",
		"IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128", "InaccessiblePaths=/run/desktopctl",
		"/desktopctl/dev/us-east-1/biokeytic-io/github", "/desktopctl/dev/us-east-1/biokeytic-io/agents",
		"/desktopctl/dev/us-east-1/biokeytic-io/bridgectl",
	} {
		if !strings.Contains(preview.String(), expected) {
			t.Fatalf("missing %q", expected)
		}
	}
	for _, forbidden := range []string{"get-secret-value", "/home/ubuntu/.ssh", "execution-runtime-ready"} {
		if strings.Contains(preview.String(), forbidden) {
			t.Fatalf("unsafe preview content %q", forbidden)
		}
	}
	if handled, err := handleCreateBootstrapProfile(cmd, "execution-v1", true, "prod", "us-east-1", "biokeytic-io"); !handled || err == nil {
		t.Fatal("production execution profile was allowed")
	}
}
