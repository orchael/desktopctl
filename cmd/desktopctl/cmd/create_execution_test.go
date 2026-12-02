package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/orchael/desktopctl/internal/awsx"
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

func TestExecutionCreateBindingRejectsAMIProfileOrTenantSubstitution(t *testing.T) {
	tenant := "01234567-0123-0123-0123-012345678901"
	binding := executionCreateBinding{
		TenantID: tenant, LeaseID: "11234567-0123-0123-0123-012345678901",
		WorkspaceID: "21234567-0123-0123-0123-012345678901", ProvisionRunID: "31234567-0123-0123-0123-012345678901",
		ProfileID: "41234567-0123-0123-0123-012345678901", Generation: 1,
		ImageID: "ami-0123456789abcdef0", ImageOwner: "520473892387", InstanceType: "t3.large",
		BinarySHA: strings.Repeat("a", 64), BridgeVersion: "1.8.0+reviewed", Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("b", 40),
	}
	payload, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tenant, env, image string
		valid                    bool
	}{
		{"exact", tenant, "orgdev012345670123", binding.ImageID, true},
		{"wrong tenant", binding.LeaseID, "orgdev012345670123", binding.ImageID, false},
		{"wrong environment", tenant, "orgprod012345670123", binding.ImageID, false},
		{"wrong image", tenant, "orgdev012345670123", "ami-1123456789abcdef0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseExecutionCreateBinding(string(payload), tc.tenant, tc.env, tc.image, "biokeytic-io", "d-01234567", "t3.large")
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected disposition: %v", err)
			}
		})
	}
	image := awsx.AMIInfo{ID: binding.ImageID, OwnerID: binding.ImageOwner, State: "available", Architecture: "x86_64",
		Name: "desktopctl-execution-v1-20261201-1", IMDSSupport: "v2.0",
		Tags: map[string]string{"ExecutionProfile": "execution-v1", "ExecutionCapability": "bootstrap-preview-v1", "ExecutionBinarySHA256": binding.BinarySHA, "BridgeVersion": binding.BridgeVersion}}
	if err := binding.verifyAMI(&image); err != nil {
		t.Fatal(err)
	}
	image.Tags["BridgeVersion"] = "1.8.0"
	if err := binding.verifyAMI(&image); err == nil {
		t.Fatal("unreviewed Bridge version accepted")
	}
	image.Tags["BridgeVersion"] = binding.BridgeVersion
	image.Tags["ExecutionProfile"] = "standard"
	if err := binding.verifyAMI(&image); err == nil {
		t.Fatal("standard image accepted")
	}
}
