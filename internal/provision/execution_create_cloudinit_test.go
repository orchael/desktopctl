package provision

import (
	"strings"
	"testing"
)

func TestExecutionCreateCloudInitPreparesIsolationBeforeEnrollment(t *testing.T) {
	cfg := BootstrapConfig{
		GitHubOwner: "biokeytic-io", AWSRegion: "us-east-1", Environment: "orgdev012345670123",
		NoDNS: true, PackagesPreInstalled: true,
		BridgePackageVersion:       "1.6.0+reviewed",
		BridgeEnrollmentSecretPath: "arn:aws:secretsmanager:us-east-1:520473892387:secret:/desktopctl/dev/us-east-1/biokeytic-io/bridgectl-Ab1234",
	}
	data, err := RenderExecutionCreateCloudInit(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	isolation := strings.Index(data, "desktopctl-execution-isolation.service")
	enrollment := strings.Index(data, "SECRET_ID=")
	if isolation < 0 || enrollment <= isolation || strings.Contains(data, "chmod 600 /home/ubuntu/.ssh/github_ed25519") ||
		strings.Contains(data, "chmod 600 /home/ubuntu/.config/bridgectl/agents.env") ||
		strings.Contains(data, "enable --now desktopctl-execution-broker") {
		t.Fatal("unexpected credential or startup behavior in execution bootstrap")
	}
	if !strings.Contains(data, `EXPECTED_BRIDGE_VERSION="1.6.0+reviewed"`) {
		t.Fatal("execution bootstrap ignored the reviewed Bridge package version")
	}
	cfg.GitHubSecretPath = "/unsafe/github"
	if _, err := RenderExecutionCreateCloudInit(&cfg); err == nil {
		t.Fatal("ordinary GitHub credential injection was enabled")
	}
}
