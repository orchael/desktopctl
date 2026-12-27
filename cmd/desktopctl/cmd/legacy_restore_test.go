package cmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/provision"
	"github.com/orchael/desktopctl/internal/pulumi"
	"github.com/orchael/desktopctl/internal/store"
)

func TestLegacyRestoreReplacesChangedSecretSections(t *testing.T) {
	boot := &provision.BootstrapConfig{
		DesktopID: "d-0123abcd", AWSRegion: "us-east-2", AgentSecretPath: "/agents/old",
		DesktopSecretPaths: []string{"/desktop/removed", "/desktop/profile"}, ProfileSecretPath: "/desktop/profile",
	}
	original, err := provision.RenderCloudInit(boot)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := gzipBase64UserData(original)
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Desktop{DesktopID: "d-0123abcd", Region: "us-east-2", Secrets: []string{"/desktop/profile", "/desktop/added"}, RestoreSpec: &store.RestoreSpec{Version: 2, Config: map[string]string{"userDataBase64": encoded, "amiId": "ami-original"}}}
	result, err := legacyRestoreConfig(d)
	if err != nil {
		t.Fatal(err)
	}
	cloud, err := decodedUserData(result["userDataBase64"])
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"/agents/old", "/desktop/removed"} {
		if strings.Contains(cloud, old) {
			t.Errorf("removed secret path %q was replayed", old)
		}
	}
	for _, current := range []string{"/desktop/profile", "/desktop/added"} {
		if !strings.Contains(cloud, current) {
			t.Errorf("current secret path %q was omitted", current)
		}
	}
	if strings.Contains(cloud, legacyAgentMarker) {
		t.Error("removed agent section remained")
	}
	if result["amiId"] != "ami-original" || d.RestoreSpec.Config["userDataBase64"] != encoded {
		t.Error("original stack config was mutated")
	}
}

func TestVersionTwoSavedAgentSourceWorksWithMinimalConfig(t *testing.T) {
	boot := &provision.BootstrapConfig{DesktopID: "d-0123abcd", AWSRegion: "us-east-2", AgentSecretPath: "/agent"}
	cloud, err := provision.RenderCloudInit(boot)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := gzipBase64UserData(cloud)
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Desktop{
		DesktopID: boot.DesktopID,
		Secrets:   []string{"/agent", "/desktop"},
		RestoreSpec: &store.RestoreSpec{Version: 2, Config: map[string]string{
			"userDataBase64": encoded,
		}},
	}
	var status bytes.Buffer
	printDesktopStatusWithAgentSecret(&status, d, boot.AWSRegion, "", "", "")
	if !strings.Contains(status.String(), "Agent secret : /agent") || !strings.Contains(status.String(), "Secrets      : /desktop") {
		t.Fatalf("version 2 source not labeled correctly: %s", status.String())
	}
	agentPath, desktopPaths, replaceAgent := reloadSecretPaths(d, "", d.Secrets)
	if agentPath != "/agent" || len(desktopPaths) != 1 || desktopPaths[0] != "/desktop" || replaceAgent {
		t.Fatalf("version 2 source routed incorrectly: agent=%q desktop=%v replace=%v", agentPath, desktopPaths, replaceAgent)
	}
}

func TestLegacyFailedRestoreRetryChangesUserDataAndRequestsReplacement(t *testing.T) {
	boot := &provision.BootstrapConfig{DesktopID: "d-0123abcd", AWSRegion: "us-east-2"}
	cloud, err := provision.RenderCloudInit(boot)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := gzipBase64UserData(cloud)
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Desktop{DesktopID: boot.DesktopID, Region: boot.AWSRegion, State: store.StateFailed, FailurePhase: "unpark", RestoreSpec: &store.RestoreSpec{Version: 2, Config: map[string]string{"userDataBase64": encoded}}}
	if !shouldReplaceFailedUnparkInstance(d) {
		t.Fatal("failed version 2 restore did not request replacement")
	}
	first, err := restoreStackConfigForRetry(d, nil, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := restoreStackConfigForRetry(d, nil, "second")
	if err != nil {
		t.Fatal(err)
	}
	if first["replaceInstanceOnRestore"] != "true" || first["userDataBase64"] == second["userDataBase64"] {
		t.Fatal("legacy retry reused failed cloud-init")
	}
	decoded, err := decodedUserData(first["userDataBase64"])
	if err != nil || !strings.Contains(decoded, "desktopctl restore retry first") {
		t.Fatalf("legacy retry nonce missing: %v", err)
	}
}

func TestLegacyRestoreRejectsUnknownCloudInit(t *testing.T) {
	encoded, err := gzipBase64UserData("#cloud-config\nruncmd:\n  - echo unknown\n")
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Desktop{DesktopID: "d-0123abcd", RestoreSpec: &store.RestoreSpec{Version: 2, Config: map[string]string{"userDataBase64": encoded}}}
	if _, err := legacyRestoreConfig(d); err == nil {
		t.Fatal("unknown cloud-init was accepted")
	}
}

func TestLegacyRestoreOptionalSecretSections(t *testing.T) {
	for _, tc := range []struct {
		name, agent            string
		original, current      []string
		wantAgent, wantDesktop bool
	}{
		{name: "neither"},
		{name: "agent only", agent: "/agent", original: nil, current: []string{"/agent"}, wantAgent: true},
		{name: "desktop only", original: []string{"/desktop"}, current: []string{"/desktop"}, wantDesktop: true},
		{name: "secrets added later", current: []string{"/desktop/new"}, wantDesktop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boot := &provision.BootstrapConfig{DesktopID: "d-0123abcd", AWSRegion: "us-east-2", AgentSecretPath: tc.agent, DesktopSecretPaths: tc.original}
			original, err := provision.RenderCloudInit(boot)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := gzipBase64UserData(original)
			if err != nil {
				t.Fatal(err)
			}
			d := &store.Desktop{DesktopID: boot.DesktopID, Region: boot.AWSRegion, Secrets: tc.current, RestoreSpec: &store.RestoreSpec{Version: 2, Config: map[string]string{"userDataBase64": encoded}}}
			result, err := legacyRestoreConfig(d)
			if err != nil {
				t.Fatal(err)
			}
			cloud, err := decodedUserData(result["userDataBase64"])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(cloud, legacyAgentMarker) != tc.wantAgent || strings.Contains(cloud, legacyDesktopMarker) != tc.wantDesktop {
				t.Fatalf("wrong optional sections: agent=%v desktop=%v", strings.Contains(cloud, legacyAgentMarker), strings.Contains(cloud, legacyDesktopMarker))
			}
		})
	}
}

func TestLegacyCandidateRequiresMatchingFleetAndWorkspace(t *testing.T) {
	ctx := context.Background()
	s := store.NewInMemoryStore()
	d := &store.Desktop{DesktopID: "d-0123abcd", State: store.StateStopped, InstanceType: "m7i.large", AMIID: "ami-one", Region: "us-east-2", Environment: "dev", GitHubOwner: "orchael", WorkspaceMode: "efs", WorkspaceName: "work"}
	if err := s.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	w := &store.Workspace{Environment: "dev", WorkspaceName: "work", EFSFileSystemID: "fs-one", EFSAccessPointID: "fsap-one", AttachedDesktopID: d.DesktopID, State: store.WorkspaceStateAttached}
	if err := s.CreateWorkspace(ctx, w); err != nil {
		t.Fatal(err)
	}
	config := pulumi.StackConfig{"desktopId": d.DesktopID, "instanceType": d.InstanceType, "amiId": d.AMIID, "environment": d.Environment, "githubOwner": d.GitHubOwner, "aws:region": d.Region, "workspaceMode": "efs", "workspaceName": "work", "workspaceEFSFileSystemId": "fs-one", "workspaceEFSAccessPointId": "fsap-one", "volumeSize": "100", "userDataBase64": "encoded", "subnetId": "subnet-one", "securityGroupId": "sg-one", "instanceProfile": "profile-one"}
	if err := validateLegacyRestoreCandidate(ctx, s, d, config); err != nil {
		t.Fatal(err)
	}
	config["workspaceEFSAccessPointId"] = "fsap-other"
	if err := validateLegacyRestoreCandidate(ctx, s, d, config); err == nil {
		t.Fatal("wrong access point was accepted")
	}
}

func TestReconcileDeployedInstanceAllowsVerifiedResizeOnly(t *testing.T) {
	d := &store.Desktop{InstanceType: "m8i.large", AMIID: "ami-one"}
	config := pulumi.StackConfig{"instanceType": "m7i.large", "amiId": "ami-one", "subnetId": "subnet-one", "securityGroupId": "sg-one"}
	status := &awsx.EC2InstanceStatus{State: "stopped", InstanceType: "m8i.large", ImageID: "ami-one", SubnetID: "subnet-one", SecurityGroupIDs: []string{"sg-one"}}
	if err := reconcileDeployedInstance(d, config, status); err != nil {
		t.Fatal(err)
	}
	if config["instanceType"] != "m8i.large" {
		t.Fatal("verified resize not carried into restore config")
	}
	status.SubnetID = "subnet-other"
	if err := reconcileDeployedInstance(d, config, status); err == nil {
		t.Fatal("wrong live subnet was accepted")
	}
}
