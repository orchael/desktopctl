package provision

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orchael/desktopctl/internal/config"
	"gopkg.in/yaml.v3"
)

func TestRenderCloudInit(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-001",
		Hostname:         "d-001.desktops.orchael.dev",
		GitHubOwner:      "acme",
		Repos:            []string{"github.com/acme/app-one", "github.com/acme/app-two"},
		WorkspacePath:    "/workspace",
		BridgePort:       9445,
		GitHubSecretPath: "/desktopctl/acme/github",
		AWSRegion:        "us-east-1",
		Environment:      "dev",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"#cloud-config",
		"d-001",
		"acme",
		"app-one",
		"app-two",
		"/workspace",
		"9445",
		"/desktopctl/acme/github",
		"us-east-1",
		"bridgectl",
		`config["cert_renewal_check_interval"] = "10m"`,
		"docker",
		"tmux",
		"certbot",
		"dns-route53",
		"d-001.desktops.orchael.dev",
		"/home/ubuntu/.config/gh/hosts.yml",
		"gh auth setup-git --hostname github.com",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output missing %q", want)
		}
	}
}

func TestRenderCloudInitRunnerAgentContext(t *testing.T) {
	for _, profile := range []string{"", "markcallen/ai-desktop-profile"} {
		out, err := RenderCloudInit(&BootstrapConfig{
			DesktopID: "d-runner-context", DesktopProfile: profile,
			WorkspacePath: "/workspace", PackagesPreInstalled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "runner_agent_context.py") || !strings.Contains(out, "desktopctl:runner-context begin") {
			t.Fatal("runner context installer missing")
		}
		if !strings.Contains(out, "/usr/local/go/bin:/opt/flutter/bin") {
			t.Fatal("runner context detection PATH omits installed Go or Flutter")
		}
		if !strings.Contains(out, "/usr/bin/python3 /opt/desktopctl/runner_agent_context.py") {
			t.Fatal("runner context must use the system Python regardless of profile PATH")
		}
		var document map[string]any
		if err := yaml.Unmarshal([]byte(out), &document); err != nil {
			t.Fatalf("runner context cloud-init is invalid YAML: %v", err)
		}
		if profile != "" {
			if !strings.Contains(out, "ai-desktop-profile/agent-context.md") {
				t.Fatal("selected profile context missing")
			}
			if strings.Index(out, "Desktop profile installed:") > strings.Index(out, "python3 /opt/desktopctl/runner_agent_context.py") {
				t.Fatal("runner context must install after the profile")
			}
		}
	}
}

func TestRenderCloudInitBridgeEnrollment(t *testing.T) {
	const secret = "/desktopctl/dev/us-east-1/acme/bridgectl"
	base := &BootstrapConfig{DesktopID: "d-001", AWSRegion: "us-east-1"}
	without, err := RenderCloudInit(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "bridge_enroll.py") {
		t.Fatal("unconfigured bootstrap must not run Bridge enrollment")
	}
	base.BridgeEnrollmentSecretPath = secret
	with, err := RenderCloudInit(base)
	if err != nil {
		t.Fatal(err)
	}
	service := strings.Index(with, `systemctl --user start bridgectl`)
	login := strings.Index(with, `python3 /opt/desktopctl/bridge_enroll.py`)
	if service < 0 || login <= service {
		t.Fatal("Bridge enrollment must run after the user service starts")
	}
	if !strings.Contains(with, base64.StdEncoding.EncodeToString([]byte(secret))) || !strings.Contains(with, `--query SecretString --output text`) {
		t.Fatal("Bridge enrollment must fetch the selected secret at bootstrap")
	}
	if strings.Contains(with, `EnvironmentFile=-%h/.config/bridgectl/bridge-enrollment.env`) {
		t.Fatal("machine credential must not be provided to the service")
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(with), &doc); err != nil {
		t.Fatalf("Bridge enrollment cloud-init is invalid YAML: %v", err)
	}
	for _, entry := range doc["runcmd"].([]any) {
		script, ok := entry.(string)
		if !ok || !strings.Contains(script, "bridge_enroll.py") {
			continue
		}
		check := exec.Command("bash", "-n")
		check.Stdin = strings.NewReader(script)
		if output, err := check.CombinedOutput(); err != nil {
			t.Fatalf("Bridge enrollment shell syntax: %v: %s", err, output)
		}
		return
	}
	t.Fatal("Bridge enrollment command missing from runcmd")
}

func TestBridgeEnrollmentFailureDoesNotStopBootstrap(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID: "d-001", AWSRegion: "us-east-1",
		BridgeEnrollmentSecretPath: "/desktopctl/dev/us-east-1/acme/bridgectl",
	}
	rendered, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatal(err)
	}
	var enrollmentScript string
	for _, entry := range doc["runcmd"].([]any) {
		if script, ok := entry.(string); ok && strings.Contains(script, "bridge_enroll.py") {
			enrollmentScript = script
			break
		}
	}
	if enrollmentScript == "" {
		t.Fatal("enrollment script missing")
	}
	for _, tc := range []struct {
		name, fail string
	}{
		{"secret retrieval fails", "aws"},
		{"login fails", "login"},
		{"login succeeds", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			stubs := map[string]string{
				"aws":  "#!/bin/sh\n[ \"$BRIDGE_TEST_FAIL\" = aws ] && exit 1\nprintf '{\"BRIDGECTL_ENROLL_KEY\":\"test\"}'\n",
				"sudo": "#!/bin/sh\ncase \"$*\" in *bridge_enroll.py*) [ \"$BRIDGE_TEST_FAIL\" = login ] && exit 1;; esac\nexit 0\n",
				"id":   "#!/bin/sh\nprintf 1000\n",
			}
			for name, content := range stubs {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0700); err != nil {
					t.Fatal(err)
				}
			}
			script := strings.ReplaceAll(enrollmentScript, "/opt/desktopctl", filepath.Join(dir, "opt")) + "\nprintf completion-marker\n"
			cmd := exec.Command("bash", "-ec", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "BRIDGE_TEST_FAIL="+tc.fail)
			output, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(output), "completion-marker") {
				t.Fatalf("script error = %v, output = %q", err, output)
			}
			if strings.Contains(string(output), "WARNING: Bridge enrollment failed") != (tc.fail != "") {
				t.Fatalf("unexpected enrollment warning: %q", output)
			}
		})
	}
}

func TestBridgeEnrollmentHelper(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	cmd := exec.Command(python, "-m", "unittest", "discover", "-s", ".", "-p", "bridge_enroll_test.py")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Bridge enrollment helper tests failed: %v: %s", err, output)
	}
}

func TestRunnerAgentContextHelper(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	cmd := exec.Command(python, "-m", "unittest", "discover", "-s", ".", "-p", "runner_agent_context_test.py")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Runner agent context helper tests failed: %v: %s", err, output)
	}
}

func TestRenderCloudInit_SaaSWithoutDNSOrGitHubSecret(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID: "d-1234abcd", Hostname: "d-1234abcd.invalid",
		GitHubOwner: "orchael", AWSRegion: "ca-central-1", NoDNS: true,
		PackagesPreInstalled: false,
	}
	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}
	for _, forbidden := range []string{"certbot certonly", "desktopctl-setup-tls", "aws secretsmanager get-secret-value", "gh auth setup-git"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("SaaS cloud-init still contains %q", forbidden)
		}
	}
	for _, required := range []string{"systemctl start novnc-desktop", "bridgectl"} {
		if !strings.Contains(out, required) {
			t.Errorf("SaaS cloud-init missing %q", required)
		}
	}
}

func TestRenderCloudInit_noNPMRCByDefault(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-npm-default",
		Hostname:         "d-npm-default.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	if strings.Contains(out, "/home/ubuntu/.npmrc") {
		t.Fatal("cloud-init should not write a user-level .npmrc when no GitHub Packages scopes are configured")
	}
	if strings.Contains(out, "@acme:registry=https://npm.pkg.github.com") {
		t.Fatal("cloud-init should not map the GitHub owner scope to GitHub Packages implicitly")
	}
}

func TestRenderCloudInit_npmGitHubScopes(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-npm-scopes",
		Hostname:         "d-npm-scopes.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		NPMGitHubScopes:  []string{"@private-tools", "acme"},
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"/home/ubuntu/.npmrc",
		"@acme:registry=https://npm.pkg.github.com",
		"@private-tools:registry=https://npm.pkg.github.com",
		"//npm.pkg.github.com/:_authToken=%s",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output missing %q", want)
		}
	}
}

func TestRenderCloudInit_defaults(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-002",
		Hostname:    "d-002.desktops.orchael.dev",
		GitHubOwner: "acme",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	if !strings.Contains(out, "/workspace") {
		t.Error("expected default workspace path /workspace")
	}
	if !strings.Contains(out, "9445") {
		t.Error("expected default bridge port 9445")
	}
}

func TestRenderCloudInit_createsPrivateCodexHome(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-codex-home",
		Hostname:    "d-codex-home.desktops.orchael.dev",
		GitHubOwner: "acme",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	for _, want := range []string{
		"if [ -L /home/ubuntu/.codex ]; then",
		"ERROR: /home/ubuntu/.codex must not be a symlink",
		"exit 1",
		"install -d -o ubuntu -g ubuntu -m 0700 /home/ubuntu/.codex || exit 1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered cloud-init does not secure the native Codex home with %q", want)
		}
	}
}

func TestRenderCloudInit_efsWorkspace(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-efs",
		Hostname:         "d-efs.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		WorkspacePath:    "/workspace",
		WorkspaceMode:    "efs",
		WorkspaceName:    "factory-dev",
		EFSFileSystemID:  "fs-123",
		EFSAccessPointID: "fsap-123",
		Repos:            []string{"github.com/acme/repo"},
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		`EFS_FILE_SYSTEM_ID="fs-123"`,
		`EFS_ACCESS_POINT_ID="fsap-123"`,
		`if ! command -v mount.efs >/dev/null 2>&1; then`,
		`apt-get -o DPkg::Lock::Timeout=600 install -y --no-install-recommends amazon-efs-utils`,
		`ERROR: EFS workspace mode requires amazon-efs-utils mount.efs`,
		`mount -t efs -o tls,accesspoint="$EFS_ACCESS_POINT_ID" "$EFS_FILE_SYSTEM_ID:/" "$WORKSPACE"`,
		`_netdev,tls,accesspoint=%s`,
		`refusing to clone repositories onto local disk`,
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output missing %q", want)
		}
	}
	for _, reject := range []string{
		`amazon-efs-utils || true`,
		`mount -t nfs4`,
		`nfs4 _netdev`,
	} {
		if strings.Contains(out, reject) {
			t.Errorf("rendered output should not contain %q", reject)
		}
	}
}

func TestRenderCloudInit_noSecretInOutput(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-003",
		Hostname:         "d-003.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// The rendered output should reference the secret path, not a literal secret value.
	// In this template the token is retrieved at runtime via AWS CLI, so no literal
	// token should appear.
	if strings.Contains(out, "ghp_") {
		t.Error("rendered cloud-init must not contain a literal GitHub PAT")
	}
}

func TestRenderCloudInit_ghAuthUsesTokenLogin(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-gh",
		Hostname:         "d-gh.desktops.orchael.dev",
		GitHubOwner:      "repo-org",
		GitHubSecretPath: "/desktopctl/repo-org/github",
		AWSRegion:        "us-east-1",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		`if ! GITHUB_LOGIN=$(GH_TOKEN="$GITHUB_TOKEN" gh api user --jq .login); then`,
		`ERROR: could not resolve GitHub login from token`,
		`if [ -z "$GITHUB_LOGIN" ]; then`,
		`ERROR: GitHub token resolved to an empty login`,
		`printf '    user: %s\n' "$GITHUB_LOGIN"`,
		`printf '    users:\n'`,
		`printf '        %s:\n' "$GITHUB_LOGIN"`,
		`printf '            oauth_token: %s\n' "$GITHUB_TOKEN"`,
		`printf '%s\n' '#!/bin/sh'`,
		`printf '%s\n' 'real_gh=/usr/bin/gh'`,
		`unset GH_TOKEN GITHUB_TOKEN`,
		`exec "$real_gh" "$@"`,
		`unset GITHUB_LOGIN`,
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered GitHub auth block missing %q", want)
		}
	}

	if strings.Contains(out, `printf '    user: %s\n' "$OWNER"`) {
		t.Error("gh hosts.yml must use the token login, not the repository owner")
	}
	if strings.Contains(out, `OWNER="{{ .GitHubOwner }}"`) {
		t.Error("rendered GitHub auth block should not assign GitHubOwner as gh account owner")
	}
	if strings.Contains(out, `! "$real_gh" auth status`) {
		t.Error("gh wrapper should not allow valid-but-wrong inherited tokens to shadow persisted auth")
	}
}

func TestRenderCloudInit_bridgectlClearsGitHubTokenOverrides(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-gh-env",
		Hostname:         "d-gh-env.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		AWSRegion:        "us-east-1",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		`default_config = {`,
		`"persistence": {`,
		`config.setdefault("persistence", {})["db_path"] = "/home/ubuntu/.config/bridgectl/sessions.db"`,
		`"providers": {`,
		`os.makedirs(os.path.dirname(path), exist_ok=True)`,
		`config = default_config`,
		`bridgectl.service.d/github-auth.conf`,
		`UnsetEnvironment=GH_TOKEN GITHUB_TOKEN`,
		`Environment=PATH=/home/ubuntu/.local/bin:`,
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered bridgectl service setup missing %q", want)
		}
	}
}

func TestRenderCloudInit_validYAML(t *testing.T) {
	cases := []struct {
		name string
		cfg  *BootstrapConfig
	}{
		{
			name: "without agent secret",
			cfg: &BootstrapConfig{
				DesktopID:        "d-yaml",
				Hostname:         "d-yaml.desktops.orchael.dev",
				GitHubOwner:      "acme",
				Repos:            []string{"github.com/acme/myrepo"},
				WorkspacePath:    "/workspace",
				AWSRegion:        "us-east-1",
				Environment:      "dev",
				GitHubSecretPath: "/desktopctl/acme/github",
			},
		},
		{
			name: "with agent secret",
			cfg: &BootstrapConfig{
				DesktopID:        "d-yaml",
				Hostname:         "d-yaml.desktops.orchael.dev",
				GitHubOwner:      "acme",
				Repos:            []string{"github.com/acme/myrepo"},
				WorkspacePath:    "/workspace",
				AWSRegion:        "us-east-1",
				Environment:      "dev",
				GitHubSecretPath: "/desktopctl/acme/github",
				AgentSecretPath:  "/desktopctl/acme/agents",
			},
		},
		{
			name: "with desktop profile",
			cfg: &BootstrapConfig{
				DesktopID:          "d-yaml-profile",
				GitHubOwner:        "acme",
				DesktopProfile:     "orchael/crew:profiles/reviewer",
				ProfileSecretPath:  "/desktopctl/acme/profiles/reviewer",
				DesktopSecretPaths: []string{"/desktopctl/acme/profiles/reviewer"},
			},
		},
		{
			name: "with tailscale and step-ca",
			cfg: &BootstrapConfig{
				DesktopID:           "d-yaml",
				Hostname:            "d-yaml.desktops.orchael.dev",
				GitHubOwner:         "acme",
				WorkspacePath:       "/workspace",
				AWSRegion:           "us-east-1",
				Environment:         "dev",
				GitHubSecretPath:    "/desktopctl/acme/github",
				TailscaleNetwork:    "acme-tailnet",
				TailscaleSecretPath: "/desktopctl/acme/tailscale/acme-tailnet",
				StepCAServerDNS:     "ca.tailnet.ts.net",
				StepCAProvisioner:   "desktopctl",
				StepCASecretPath:    "/desktopctl/acme/step-ca/ca.tailnet.ts.net",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := RenderCloudInit(tc.cfg)
			if err != nil {
				t.Fatalf("RenderCloudInit: %v", err)
			}

			var v any
			if err := yaml.Unmarshal([]byte(out), &v); err != nil {
				t.Errorf("rendered cloud-init is not valid YAML: %v", err)
			}
		})
	}
}

func TestRenderCloudInit_tailscale(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:           "d-ts",
		Hostname:            "d-ts.desktops.orchael.dev",
		GitHubOwner:         "acme",
		GitHubSecretPath:    "/desktopctl/acme/github",
		AWSRegion:           "us-east-1",
		TailscaleNetwork:    "acme-tailnet",
		TailscaleSecretPath: "/desktopctl/acme/tailscale/acme-tailnet",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"tailscale.com/install.sh",
		"TAILSCALE_INSTALL=$(mktemp)",
		"systemctl enable tailscaled",
		"/desktopctl/acme/tailscale/acme-tailnet",
		"TS_AUTHKEY",
		"tailscale up",
		"--hostname \"$TAILSCALE_HOSTNAME\"",
		"--ssh=true",
		"TAILSCALE_NETWORK",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("Tailscale block missing %q", want)
		}
	}
	if strings.Contains(out, "curl -fsSL https://tailscale.com/install.sh | sh") {
		t.Error("Tailscale install should not pipe curl directly into sh")
	}
	if strings.Contains(out, "--ssh=false") {
		t.Error("Tailscale SSH should be enabled so tailscale ssh can verify desktops")
	}
}

func TestRenderCloudInit_stepCAWaitsForDNSAndRestartsAfterTailscale(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:           "d-ca",
		Hostname:            "d-ca.desktops.orchael.dev",
		GitHubOwner:         "acme",
		GitHubSecretPath:    "/desktopctl/acme/github",
		AWSRegion:           "us-east-1",
		TailscaleNetwork:    "acme-tailnet",
		TailscaleSecretPath: "/desktopctl/acme/tailscale/acme-tailnet",
		StepCAServerDNS:     "ca.tailnet.ts.net",
		StepCAFingerprint:   "abcdef",
		StepCAProvisioner:   "desktopctl",
		StepCASecretPath:    "/desktopctl/acme/step-ca/ca.tailnet.ts.net",
		StepCAClients: []StepCAClient{
			{Issuer: "mark-macbook", PublicKey: "ssh-ed25519 AAAA mark", Required: true},
		},
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"getent hosts \"$STEP_CA\"",
		"/opt/desktopctl/apt-with-lock apt-get update",
		"/opt/desktopctl/apt-with-lock apt-get install -y step-cli",
		"packages.smallstep.com/stable/debian",
		"STEP_CA_ROOT=\"/root/.step/certs/root_ca.crt\"",
		"STEP_CA_API_ROOT=\"$STEP_CA_ROOT\"",
		"STEP_CA_PERSISTENT_PASSWORD_FILE=\"/home/ubuntu/.config/bridgectl/step-ca-provisioner-password\"",
		"step ca health --ca-url \"https://${STEP_CA}\" --root \"$STEP_CA_ROOT\"",
		"step ca bootstrap --ca-url \"https://${STEP_CA}\" --fingerprint \"$STEP_CA_FINGERPRINT\" --install --force",
		"/etc/ssl/certs/ISRG_Root_X1.pem",
		"/etc/ssl/certs/ISRG_Root_X2.pem",
		"python3-yaml",
		"STEP_CA_PROVISIONER_PASSWORD",
		"install -o ubuntu -g ubuntu -m 600 /dev/null \"$STEP_CA_PERSISTENT_PASSWORD_FILE\"",
		"printf '%s\\n' \"$STEP_CA_PROVISIONER_PASSWORD\" > \"$STEP_CA_PERSISTENT_PASSWORD_FILE\"",
		"STEP_CA_PASSWORD_FILE=$(mktemp)",
		"STEP_CA_TOKEN_FILE=$(mktemp)",
		"STEP_CA_CSR_FILE=$(mktemp)",
		"STEP_CA_SIGN_REQUEST=$(mktemp)",
		"STEP_CA_SIGN_RESPONSE=$(mktemp)",
		"TAILSCALE_DNS_NAME=$(tailscale status --json",
		"DNS:${TAILSCALE_DNS_NAME}",
		"--san \"$TAILSCALE_DNS_NAME\"",
		"step ca token",
		"--root \"$STEP_CA_API_ROOT\"",
		"openssl req -new",
		"-addext \"subjectAltName=${CSR_SANS}\"",
		"json.dump({\"csr\": csr, \"ott\": token}, output_file)",
		"\"https://${STEP_CA}/1.0/sign\"",
		"cert_file.write(response[\"crt\"])",
		"server.crt",
		"install -o ubuntu -g ubuntu -m 0644 \"$STEP_CA_ROOT\" \"$CERT_DIR/step-ca-root.crt\"",
		"bridgectl.service.d/step-ca.conf",
		"EnvironmentFile=-%%h/.config/bridgectl/step-ca.env",
		"TAILSCALE_IP=$(tailscale ip -4 | head -n 1)",
		"server[\"listen\"]",
		"\"$TAILSCALE_IP:9445\"",
		"/home/ubuntu/.config/bridgectl/certs/jwt-clients",
		"mark-macbook.pub",
		"STEP_CA_CLIENTS_JSON_B64",
		"\"d-ca.desktops.orchael.dev\" \"$CERT_NAME\" \"$TAILSCALE_DNS_NAME\"",
		"server_config = config.setdefault(\"server\", {})",
		"existing_sans = server_config.get(\"san\") or []",
		"if isinstance(existing_sans, str):",
		"sans = [name for name in [hostname, cert_name, tailscale_dns_name] if name]",
		"server_config[\"san\"] = list(dict.fromkeys([*existing_sans, *sans]))",
		"step_ca_config[\"clients\"]",
		"step_ca_config[\"provisioner\"] = provisioner",
		"step_ca_config[\"provisioner_password_file\"] = provisioner_password_file",
		"step-ca-root.crt",
		"config[\"tls\"]",
		"server.key",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("step-ca block missing %q", want)
		}
	}
	if strings.Contains(out, "/tmp/step-ca-password") {
		t.Error("step-ca password file should use mktemp, not a fixed /tmp path")
	}
	if strings.Contains(out, "step ca certificate") {
		t.Error("step-ca certificate issuance should use the sign API, not step ca certificate")
	}
	if strings.Contains(out, "install -o ubuntu -g ubuntu -m 0644 \"$STEP_CA_API_ROOT\" \"$CERT_DIR/step-ca-root.crt\"") {
		t.Error("bridgectl client CA bundle must use the Step CA root, not the API fallback root")
	}
	if strings.Contains(out, "\n      apt-get install -y step-cli") {
		t.Error("step-ca package install should wait for apt/dpkg locks")
	}

	if strings.Index(out, "Tailscale network attachment") > strings.Index(out, "step-ca trust/bootstrap") {
		t.Error("step-ca block should render after Tailscale so private CA DNS can become available first")
	}
}

func TestRenderCloudInit_aptCommandsWaitForLocks(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-apt",
		Hostname:         "d-apt.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		AWSRegion:        "us-east-1",
		StepCAServerDNS:  "ca.tailnet.ts.net",
		StepCASecretPath: "/desktopctl/acme/step-ca/ca.tailnet.ts.net",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"cat >/opt/desktopctl/apt-with-lock <<'SH'",
		"/var/lib/dpkg/lock-frontend",
		"ERROR: fuser is required to wait for apt/dpkg locks",
		"DPkg::Lock::Timeout",
		"/opt/desktopctl/apt-with-lock apt-get install -y --no-install-recommends curl gpg ca-certificates",
		"/opt/desktopctl/apt-with-lock apt-get install -y --allow-downgrades --no-install-recommends \"bridgectl=${EXPECTED_BRIDGE_VERSION}\"",
		"/opt/desktopctl/apt-with-lock dpkg -i /tmp/amazon-cloudwatch-agent.deb",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("cloud-init should include apt lock handling %q", want)
		}
	}
}

func TestRenderCloudInit_runcmdEntriesAreStrings(t *testing.T) {
	for _, preInstalled := range []bool{false, true} {
		cfg := &BootstrapConfig{
			DesktopID:            "d-runcmd",
			Hostname:             "d-runcmd.desktops.orchael.dev",
			GitHubOwner:          "acme",
			Repos:                []string{"github.com/acme/repo"},
			WorkspacePath:        "/workspace",
			AWSRegion:            "us-east-1",
			GitHubSecretPath:     "/desktopctl/acme/github",
			PackagesPreInstalled: preInstalled,
		}
		out, err := RenderCloudInit(cfg)
		if err != nil {
			t.Fatalf("RenderCloudInit (preInstalled=%v): %v", preInstalled, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("YAML parse (preInstalled=%v): %v", preInstalled, err)
		}
		runcmd, ok := doc["runcmd"].([]any)
		if !ok {
			t.Fatalf("runcmd is not a list (preInstalled=%v)", preInstalled)
		}
		for i, entry := range runcmd {
			switch entry.(type) {
			case string:
				// valid
			case []any:
				// valid — array form
			default:
				t.Errorf("runcmd[%d] is %T, not a string or array (preInstalled=%v); value: %v", i, entry, preInstalled, entry)
			}
		}
	}
}

func TestBridgectlReleasePin(t *testing.T) {
	// AUTH-5: image builds and boot-time validation must target the same release.
	const want = "v1.14.3"
	if BridgectlVersion != want {
		t.Errorf("CLI bridge pin = %q, want %q", BridgectlVersion, want)
	}
	variables, err := os.ReadFile("../../packer/variables.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^bridgectl_version\s*=\s*"([^"]+)"\s*$`).FindSubmatch(variables)
	if len(match) != 2 {
		t.Fatal("Packer variables must contain one bridgectl_version pin")
	}
	if got := string(match[1]); got != want {
		t.Errorf("Packer bridge pin = %q, want %q", got, want)
	}
	for _, preinstalled := range []bool{false, true} {
		out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-version", PackagesPreInstalled: preinstalled})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `EXPECTED_BRIDGE_VERSION="1.14.3"`) {
			t.Errorf("cloud-init must require package 1.14.3 (preinstalled=%v)", preinstalled)
		}
	}
}

const testManagedProviderHelperSHA256 = "56757a12d8974a26b81c4763e0565c543888a700adbf221c45a4375e02e1bb62"

func TestManagedProviderRequiresBakedHelperDigest(t *testing.T) {
	cfg := &BootstrapConfig{CodexWorkspaceEdits: true, PackagesPreInstalled: true, BridgePackageVersion: "1.14.3", WorkspacePath: "/workspace", WorkspaceMode: "local"}
	for _, digest := range []string{"", "bad", strings.Repeat("A", 64), strings.Repeat("a", 63) + "'"} {
		cfg.ManagedProviderHelperSHA256 = digest
		if _, err := RenderCloudInit(cfg); err == nil {
			t.Fatalf("accepted invalid baked helper digest %q", digest)
		}
	}
	cfg.ManagedProviderHelperSHA256 = testManagedProviderHelperSHA256
	if _, err := RenderCloudInit(cfg); err != nil {
		t.Fatalf("rejected valid baked helper digest: %v", err)
	}
}

func TestCodexWorkspaceEditsIndependentOfReview(t *testing.T) {
	cfg := BootstrapConfig{CodexWorkspaceEdits: true, PackagesPreInstalled: true, BridgePackageVersion: "1.14.2", ManagedProviderHelperSHA256: testManagedProviderHelperSHA256}
	out, err := RenderCloudInit(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	check := strings.Index(out, `sudo -H -u ubuntu /usr/bin/python3 -I "$helper" --workspace-edits || exit 1`)
	guard := strings.Index(out, `[ -L /workspace ] || [ "$(findmnt -n -o TARGET -T /workspace)" != "/" ]`)
	clone := strings.Index(out, "# --- clone repositories ---")
	if !strings.Contains(out, "UnsetEnvironment=BRIDGE_CODEX_UNPROTECTED") || guard < 0 || guard >= check || check >= clone || clone >= strings.Index(out, "systemctl --user restart bridgectl") {
		t.Fatal("workspace checks must run on a local empty desktop before clone and startup")
	}
	for _, disabled := range []string{`/usr/bin/python3 -I "$helper" --install-codex`, "APPROVALS=1", "trust-claude-workspace"} {
		if strings.Contains(out, disabled) {
			t.Fatalf("unexpected provisioning with edit alone: %s", disabled)
		}
	}
	saved, err := json.Marshal(cfg)
	if err != nil || strings.Contains(string(saved), "CodexWorkspaceEdits") {
		t.Fatal("restores must not inherit Codex edit authority")
	}
	cfg.VerifiedCodexApprovals = true
	if _, err := RenderCloudInit(&cfg); err == nil {
		t.Fatal("workspace edits must not bypass the remote review version check")
	}
	cfg.BridgePackageVersion = "1.14.3"
	out, err = RenderCloudInit(&cfg)
	if err != nil || !strings.Contains(out, `"$helper" --codex --workspace-edits || exit 1`) {
		t.Fatalf("combined review and edits did not reach helper: %v", err)
	}
}

func TestCodexWorkspaceEditsRejectUnsafeHosts(t *testing.T) {
	for _, cfg := range []BootstrapConfig{
		{WorkspacePath: "/tmp"}, {WorkspaceMode: "efs"}, {WorkspaceName: "retained"},
		{EFSFileSystemID: "fs-123"}, {EFSAccessPointID: "fsap-123"}, {BridgePackageVersion: "1.14.1"},
	} {
		cfg.CodexWorkspaceEdits = true
		cfg.PackagesPreInstalled = true
		cfg.ManagedProviderHelperSHA256 = testManagedProviderHelperSHA256
		if _, err := RenderCloudInit(&cfg); err == nil {
			t.Fatalf("accepted unsafe Codex edits: %+v", cfg)
		}
	}
	cfg := BootstrapConfig{CodexWorkspaceEdits: true, BridgePackageVersion: "1.14.3", NoDNS: true, BridgeEnrollmentSecretPath: "/bridge"}
	if _, err := RenderCloudInit(&cfg); err == nil {
		t.Fatal("accepted base image")
	}
	cfg.PackagesPreInstalled = true
	if _, err := RenderExecutionCreateCloudInit(&cfg); err == nil || !strings.Contains(err.Error(), "unsafe execution CREATE") {
		t.Fatalf("expected execution bootstrap rejection: %v", err)
	}
}

func TestRemoteApprovalProvisioning(t *testing.T) {
	const codex = "BRIDGECTL_VERIFIED_CODEX_APPROVALS"
	const claude = "BRIDGECTL_CLAUDE_EXACT_APPROVALS"
	const experimental = "BRIDGECTL_EXPERIMENTAL_LONG_CODEX_APPROVALS"
	for _, tc := range []struct {
		codex, claude bool
		args          string
	}{
		{false, false, ""},
		{true, false, " --codex"},
		{false, true, " --claude"},
		{true, true, " --codex --claude"},
	} {
		cfg := &BootstrapConfig{
			DesktopID: "d-review", PackagesPreInstalled: true, BridgePackageVersion: "1.14.3",
			VerifiedCodexApprovals: tc.codex, ClaudeExactApprovals: tc.claude,
			ManagedProviderHelperSHA256: testManagedProviderHelperSHA256,
			BridgeEnrollmentSecretPath:  "/bridge",
		}
		out, err := RenderCloudInit(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "UnsetEnvironment=BRIDGE_CODEX_UNPROTECTED") != tc.codex ||
			strings.Contains(out, "UnsetEnvironment=BRIDGE_CLAUDE_UNPROTECTED") != tc.claude {
			t.Fatal("opted-in providers must not inherit unprotected mode")
		}
		for key, want := range map[string]bool{codex: tc.codex, claude: tc.claude, experimental: false} {
			if strings.Contains(out, "Environment="+key+"=1") != want || strings.Contains(out, "UnsetEnvironment="+key) == want {
				t.Fatalf("unexpected %s policy for %+v", key, tc)
			}
		}
		install := strings.Index(out, `/usr/bin/python3 -I "$helper" --install-codex || exit 1`)
		if (install >= 0) != tc.codex || strings.Contains(out, "desktopctl-verified-approvals") != cfg.RemoteApprovals() {
			t.Fatalf("unexpected provider installation for %+v", tc)
		}
		if !cfg.RemoteApprovals() {
			continue
		}
		if strings.Contains(out, "cat >/usr/local/bin/desktopctl-verified-approvals") ||
			!strings.Contains(out, "stat -c '%u:%g:%a'") || !strings.Contains(out, testManagedProviderHelperSHA256) {
			t.Fatal("provider helper must be verified against the baked AMI")
		}
		check := strings.Index(out, `sudo -H -u ubuntu /usr/bin/python3 -I "$helper"`+tc.args+" || exit 1")
		unit := strings.Index(out, "zzz-approvals.conf")
		stop := strings.Index(out, "systemctl --user stop bridgectl.service || exit 1")
		start := strings.Index(out, "systemctl --user restart bridgectl")
		active := strings.Index(out, "systemctl --user is-active --quiet bridgectl")
		enroll := strings.Index(out, "# --- enroll this desktop in Bridge")
		if stop < 0 || stop >= check || (install >= 0 && (stop >= install || install >= check)) || check >= unit || unit >= start || start >= active || active >= enroll {
			t.Fatalf("incorrect daemon approval sequence for %+v", tc)
		}
		var doc struct {
			RunCmd []any `yaml:"runcmd"`
		}
		if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatal(err)
		}
		for _, entry := range doc.RunCmd {
			block, ok := entry.(string)
			if !ok || !strings.Contains(block, "desktopctl-verified-approvals") && !strings.Contains(block, "zzz-approvals.conf") {
				continue
			}
			cmd := exec.Command("sh", "-n")
			cmd.Stdin = strings.NewReader(block)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("approval bootstrap syntax: %s (%v)", output, err)
			}
		}
	}
}

func TestRemoteApprovalsRejectUnsupportedImagesAndExecution(t *testing.T) {
	cfg := BootstrapConfig{
		VerifiedCodexApprovals: true, ClaudeExactApprovals: true, PackagesPreInstalled: true,
		BridgeEnrollmentSecretPath: "/bridge", NoDNS: true, AWSRegion: "us-east-1", GitHubOwner: "acme",
	}
	for _, version := range []string{"1.14.2", "1.14.3~rc1", "1.13.99"} {
		cfg.BridgePackageVersion = version
		if _, err := RenderCloudInit(&cfg); err == nil {
			t.Fatalf("accepted %q", version)
		}
	}
	cfg.BridgePackageVersion = "1.14.3"
	if _, err := RenderExecutionCreateCloudInit(&cfg); err == nil || !strings.Contains(err.Error(), "unsafe execution CREATE") {
		t.Fatalf("execution host accepted remote approvals: %v", err)
	}
	cfg.PackagesPreInstalled = false
	if _, err := RenderCloudInit(&cfg); err == nil {
		t.Fatal("accepted an image without the managed provisioning helper")
	}
	data, err := json.Marshal(cfg)
	if err != nil || strings.Contains(string(data), "Approvals") {
		t.Fatal("remote approval opt-ins must stay out of restore settings")
	}
}

func TestRenderCloudInitClaudeWorkspaceTrust(t *testing.T) {
	const command = "sudo -H -u ubuntu /usr/bin/bridgectl provider trust-claude-workspace --allow-shared-workspace /workspace || exit 1"
	for _, version := range []string{"", "1.14.1"} {
		out, err := RenderCloudInit(&BootstrapConfig{PackagesPreInstalled: true, BridgePackageVersion: version})
		if err != nil || strings.Contains(out, "trust-claude-workspace") {
			t.Fatalf("default bootstrap with version %q must leave Claude trust alone: %v", version, err)
		}
	}
	for _, version := range []string{"", "1.14.2", "1.15.0", "2.0.0"} {
		out, err := RenderCloudInit(&BootstrapConfig{
			DesktopID: "d-trust", Repos: []string{"github.com/acme/app"}, TrustClaudeWorkspace: true,
			PackagesPreInstalled: version != "", BridgePackageVersion: version,
		})
		if err != nil {
			t.Fatal(err)
		}
		guard := strings.Index(out, `[ -L /workspace ] || [ "$(findmnt -n -o TARGET -T /workspace)" != "/" ]`)
		owner := strings.Index(out, "chown ubuntu:ubuntu /workspace")
		seed := strings.Index(out, "config['hasCompletedOnboarding'] = True")
		trust := strings.Index(out, command)
		clone := strings.Index(out, "# --- clone repositories ---")
		start := strings.Index(out, "systemctl --user start bridgectl")
		if guard < 0 || guard >= owner || owner >= seed || seed >= trust || trust >= clone || clone >= start || strings.Count(out, command) != 1 {
			t.Fatalf("unsafe Claude provisioning order for version %q", version)
		}
	}
}

func TestClaudeWorkspaceTrustRefusesUnsafeBootstrap(t *testing.T) {
	for _, cfg := range []BootstrapConfig{
		{WorkspacePath: "/home/ubuntu"}, {WorkspaceMode: "efs"}, {WorkspaceName: "retained"},
		{EFSFileSystemID: "fs-123"}, {EFSAccessPointID: "fsap-123"},
		{BridgePackageVersion: "1.14.1"}, {BridgePackageVersion: "1.13.20"},
		{BridgePackageVersion: "1.14.2~rc1"}, {BridgePackageVersion: "1.14"},
	} {
		cfg.TrustClaudeWorkspace = true
		if _, err := RenderCloudInit(&cfg); err == nil {
			t.Errorf("accepted unsafe trust request: %+v", cfg)
		}
	}
	_, err := RenderExecutionCreateCloudInit(&BootstrapConfig{
		TrustClaudeWorkspace: true, BridgeEnrollmentSecretPath: "/bridge", BridgePackageVersion: "1.14.2",
		NoDNS: true, PackagesPreInstalled: true, AWSRegion: "us-east-1", GitHubOwner: "acme",
	})
	if err == nil || !strings.Contains(err.Error(), "unsafe execution CREATE") {
		t.Fatalf("execution bootstrap did not reject Claude trust: %v", err)
	}
}

func TestClaudeWorkspaceTrustStopsOnFailure(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{TrustClaudeWorkspace: true, BridgePackageVersion: "1.14.2"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		RunCmd []any `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, entry := range doc.RunCmd {
		if block, ok := entry.(string); ok && strings.Contains(block, "provider trust-claude-workspace") {
			script = block
		}
	}
	if script == "" {
		t.Fatal("missing Claude trust command")
	}
	const stubs = `
dpkg-query() { echo "$VERSION"; }
sudo() {
  case "$4" in
    /usr/bin/find) printf %s "$ENTRY" ;;
    /usr/bin/bridgectl) echo called; return "$RESULT" ;;
    *) exit 2 ;;
  esac
}
`
	for _, tc := range []struct {
		version, entry, result, want string
		success                      bool
	}{
		{"1.14.2", "", "0", "called\nready\n", true},
		{"1.14.1", "", "0", "", false},
		{"1.14.2", "x", "0", "", false},
		{"1.14.2", "", "1", "called\n", false},
	} {
		cmd := exec.Command("bash", "-c", stubs+script+"\necho ready\n")
		cmd.Env = []string{"VERSION=" + tc.version, "ENTRY=" + tc.entry, "RESULT=" + tc.result}
		output, err := cmd.Output()
		if (err == nil) != tc.success || string(output) != tc.want {
			t.Fatalf("trust step %+v: output %q, error %v", tc, output, err)
		}
	}
}

func TestRenderCloudInitMasksGenericBridgeUnit(t *testing.T) {
	// AUTH-5a: the package unit must not compete with the desktop-configured unit.
	for _, preinstalled := range []bool{false, true} {
		out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-bridge-unit", PackagesPreInstalled: preinstalled})
		if err != nil {
			t.Fatal(err)
		}
		stop := strings.Index(out, "systemctl --user disable --now bridge.service")
		mask := strings.Index(out, "ln -sfn /dev/null /home/ubuntu/.config/systemd/user/bridge.service")
		start := strings.Index(out, "systemctl --user start bridgectl")
		if stop < 0 || mask < 0 || start < 0 || stop >= mask || mask >= start {
			t.Errorf("generic unit must be stopped and masked before desktop unit starts (preinstalled=%v)", preinstalled)
		}
	}
}

func TestRenderCloudInit_versionPins(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-004",
		Hostname:    "d-004.desktops.orchael.dev",
		GitHubOwner: "acme",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// Verify install scripts do not reference floating "main" branches.
	if strings.Contains(out, "/main/install.sh") {
		t.Error("install scripts must not reference the 'main' branch; pin to a release tag")
	}
	// Cloud-init verifies the AMI's baked package and corrects drift to the
	// exact version expected by the CLI.
	wantVersion := strings.TrimPrefix(BridgectlVersion, "v")
	if !strings.Contains(out, `EXPECTED_BRIDGE_VERSION="`+wantVersion+`"`) {
		t.Errorf("cloud-init should include expected bridge package version %s", wantVersion)
	}
	if !strings.Contains(out, `"bridgectl=${EXPECTED_BRIDGE_VERSION}"`) {
		t.Error("cloud-init should install the exact bridgectl package version when the AMI drifts")
	}
	if !strings.Contains(out, "install-provider-runtime") {
		t.Error("cloud-init should refresh provider runtime after bridgectl version correction")
	}
	// cloud-init must not pull or start the old system bridge daemon.
	if strings.Contains(out, "systemctl enable ai-agent-bridge") {
		t.Error("cloud-init must not enable the ai-agent-bridge system daemon")
	}
}

func TestRenderCloudInit_packagesPreInstalled(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:            "d-ami",
		Hostname:             "d-ami.desktops.orchael.dev",
		GitHubOwner:          "acme",
		Repos:                []string{"github.com/acme/repo"},
		PackagesPreInstalled: true,
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// Package list should be absent when pre-installed
	if strings.Contains(out, "packages:") {
		t.Error("packages: block should be absent when PackagesPreInstalled is true")
	}

	// package_update should be absent
	if strings.Contains(out, "package_update:") {
		t.Error("package_update should be absent when PackagesPreInstalled is true")
	}

	// Snap nvim install should be absent
	if strings.Contains(out, "snap install nvim") {
		t.Error("snap nvim install should be absent when PackagesPreInstalled is true")
	}

	// novnc-desktop curl install should be absent
	if strings.Contains(out, "raw.githubusercontent.com/orchael/novnc-desktop") {
		t.Error("novnc-desktop install curl should be absent when PackagesPreInstalled is true")
	}

	// ai-agent-bridge Docker pull must be absent (bridge daemon is replaced by bridgectl)
	if strings.Contains(out, "ghcr.io/markcallen/ai-agent-bridge") {
		t.Error("ai-agent-bridge Docker pull must be absent (bridge daemon replaced by bridgectl user service)")
	}

	// ai-agent-bridge system daemon must not be enabled or started
	if strings.Contains(out, "systemctl enable ai-agent-bridge") {
		t.Error("must not enable ai-agent-bridge system daemon (replaced by bridgectl user service)")
	}
	if strings.Contains(out, "systemctl start ai-agent-bridge") {
		t.Error("must not start ai-agent-bridge system daemon (replaced by bridgectl user service)")
	}

	// Ballast is pinned in the AMI and must not change during first boot.
	if strings.Contains(out, "ballast update") {
		t.Error("ballast update should be absent when PackagesPreInstalled is true")
	}

	// desktopctl-setup-tls should be invoked (handles TLS, nginx, certbot)
	if !strings.Contains(out, "desktopctl-setup-tls") {
		t.Error("desktopctl-setup-tls should be invoked when PackagesPreInstalled is true")
	}
	if !strings.Contains(out, "NOVNC_HTTP_PORT") {
		t.Error("NOVNC_HTTP_PORT should be set for desktopctl-setup-tls")
	}

	// novnc-desktop service should still be enabled and started
	if !strings.Contains(out, "systemctl enable novnc-desktop") {
		t.Error("should enable novnc-desktop service when PackagesPreInstalled is true")
	}
	if !strings.Contains(out, "systemctl start novnc-desktop") {
		t.Error("should start novnc-desktop service when PackagesPreInstalled is true")
	}

	// bridgectl user service should be enabled and started
	if !strings.Contains(out, "systemctl --user enable bridgectl") {
		t.Error("should enable bridgectl systemd user service")
	}
	if !strings.Contains(out, "systemctl --user start bridgectl") {
		t.Error("should start bridgectl systemd user service")
	}

	// Repo cloning should still be present
	if !strings.Contains(out, "github.com/acme/repo") {
		t.Error("repo cloning should still be present")
	}
}

func TestRenderCloudInit_agentSecretValuesAreSystemdSafe(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-agent",
		Hostname:         "d-agent.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		AWSRegion:        "us-east-1",
		Environment:      "dev",
		AgentSecretPath:  "/desktopctl/acme/agents",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"json.dumps(v, separators=(',', ':'))",
		"json.loads(sv)",
		"value contains newline/NUL or invalid JSON",
		"print(f'{k}={sq(sv)}')",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered agent secret script missing %q", want)
		}
	}
}

func TestRenderCloudInit_desktopSecretPaths(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:          "d-sec",
		Hostname:           "d-sec.desktops.orchael.dev",
		GitHubOwner:        "acme",
		GitHubSecretPath:   "/desktopctl/acme/github",
		AWSRegion:          "us-east-1",
		Environment:        "dev",
		DesktopSecretPaths: []string{"/desktopctl/acme/myapp", "/desktopctl/acme/shared"},
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"/desktopctl/acme/myapp",
		"/desktopctl/acme/shared",
		"environment.d",
		"desktop-secrets.conf",
		".desktop-secrets",
		".bashrc",
		"json.dumps(v, separators=(',', ':'))",
		"json.loads(sv)",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("rendered output missing %q", want)
		}
	}

	var v any
	if err := yaml.Unmarshal([]byte(out), &v); err != nil {
		t.Errorf("rendered cloud-init with desktop secrets is not valid YAML: %v", err)
	}
}

func TestRenderCloudInit_noDesktopSecretPaths(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:        "d-nosec",
		Hostname:         "d-nosec.desktops.orchael.dev",
		GitHubOwner:      "acme",
		GitHubSecretPath: "/desktopctl/acme/github",
		AWSRegion:        "us-east-1",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	if !strings.Contains(out, "EnvironmentFile=-%%h/.config/environment.d/desktop-secrets.conf") {
		t.Error("optional service override should support secrets added after creation")
	}
	if strings.Contains(out, ".desktop-secrets") {
		t.Error(".desktop-secrets should be absent when DesktopSecretPaths is empty")
	}
}

func TestRenderCloudInit_swapPresent(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-swap",
		Hostname:    "d-swap.desktops.orchael.dev",
		GitHubOwner: "acme",
		AWSRegion:   "us-east-1",
		SwapSizeGB:  16,
	}
	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"swapfile",
		"fallocate",
		"mkswap",
		"swapon",
		"/etc/fstab",
		"vm.swappiness",
		"16",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("swap block missing %q", want)
		}
	}

	var v any
	if err := yaml.Unmarshal([]byte(out), &v); err != nil {
		t.Errorf("rendered cloud-init with swap is not valid YAML: %v", err)
	}
}

func TestRenderCloudInit_swapAbsent(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-noswap",
		Hostname:    "d-noswap.desktops.orchael.dev",
		GitHubOwner: "acme",
		AWSRegion:   "us-east-1",
		SwapSizeGB:  0,
	}
	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}
	if strings.Contains(out, "fallocate") || strings.Contains(out, "mkswap") {
		t.Error("swap commands should be absent when SwapSizeGB is 0")
	}
}

func TestRenderCloudInit_cloudWatch(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-cw",
		Hostname:    "d-cw.desktops.orchael.dev",
		GitHubOwner: "acme",
		AWSRegion:   "us-east-1",
	}
	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"amazon-cloudwatch-agent",
		"desktopctl/syslog",
		"desktopctl/cloud-init",
		"desktopctl/avd-provision",
		"/var/log/desktopctl-avd-provision.log",
		"retention_in_days",
		"mem_used_percent",
		"disk_used_percent",
		"'aggregation_dimensions': [['DesktopId', 'path']]",
		"'append_dimensions': {'DesktopId': '$DESKTOP_ID'}",
		"'drop_original_metrics': ['disk_used_percent', 'disk_used', 'disk_free']",
		"swap_used_percent",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("CloudWatch block missing %q", want)
		}
	}

	var v any
	if err := yaml.Unmarshal([]byte(out), &v); err != nil {
		t.Errorf("rendered cloud-init with CloudWatch is not valid YAML: %v", err)
	}
}

func TestRenderCloudInit_claudeOnboardingPreservesMCP(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-claude-onboarding", PackagesPreInstalled: true})
	if err != nil {
		t.Fatal(err)
	}
	var cloudConfig struct {
		RunCmd []string `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(out), &cloudConfig); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, command := range cloudConfig.RunCmd {
		if strings.Contains(command, "CLAUDE_JSON=/home/ubuntu/.claude.json python3 - <<'PY'") {
			script = command
			break
		}
	}
	if script == "" {
		t.Fatal("Claude onboarding script not found")
	}
	parts := strings.SplitN(script, "python3 - <<'PY'\n", 2)
	if len(parts) != 2 {
		t.Fatal("Claude onboarding Python heredoc not found")
	}
	code := strings.SplitN(parts[1], "\nPY", 2)[0]
	path := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"ballast":{"command":"/usr/local/bin/ballast"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-c", code)
	cmd.Env = append(os.Environ(), "CLAUDE_JSON="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run Claude onboarding merge: %v\n%s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if config["hasCompletedOnboarding"] != true {
		t.Fatal("Claude onboarding must be marked complete")
	}
	servers, ok := config["mcpServers"].(map[string]any)
	if !ok || servers["ballast"] == nil {
		t.Fatal("existing Ballast MCP server must survive Claude onboarding")
	}
}

func TestRenderCloudInit_persistsBootstrapLifecycle(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-lifecycle"})
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	for _, want := range []string{
		"bootcmd:",
		"/var/lib/desktopctl/bootstrap-status.json",
		`cloud-init status --wait`,
		`systemd-run --unit=desktopctl-bootstrap-status`,
		`write_status succeeded`,
		`write_status failed`,
		`mv -f "$tmp" "$status_file"`,
		`/var/log/cloud-init-output.log`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered cloud-init lifecycle reporting missing %q", want)
		}
	}
	if strings.Index(out, "bootcmd:") > strings.Index(out, "package_update:") {
		t.Error("bootstrap lifecycle watcher must start before package modules can fail")
	}
	if strings.Index(out, "systemd-run --unit=desktopctl-bootstrap-status") > strings.Index(out, "runcmd:") {
		t.Error("bootstrap lifecycle watcher must start before runcmd")
	}
	if strings.Contains(out, "NvChad") || strings.Contains(out, "tmux-plugins/tpm") {
		t.Error("runtime cloud-init must not install the AMI-only terminal workflow")
	}
}

func TestRenderCloudInit_withAVDs(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:            "d-avd",
		Hostname:             "d-avd.desktops.orchael.dev",
		GitHubOwner:          "acme",
		AWSRegion:            "us-east-1",
		PackagesPreInstalled: true,
		AVDs: []config.AVDConfig{
			{Name: "flutter_dev", Image: "system-images;android-35;google_apis;x86_64", Device: "pixel_6"},
			{Name: "wear_dev", Image: "system-images;android-33;google_apis;x86_64"},
		},
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	checks := []string{
		"ansible-playbook",
		"/opt/desktopctl/desktop-setup.yml",
		"base64 -d",
		"avd-vars.json",
		"< /dev/null > /var/log/desktopctl-avd-provision.log 2>&1",
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("AVD block missing %q", want)
		}
	}

	// Decode the base64 blob and verify AVD content is present in the JSON.
	re := regexp.MustCompile(`echo '([A-Za-z0-9+/=]+)' \| base64 -d`)
	m := re.FindStringSubmatch(out)
	if len(m) < 2 {
		t.Fatal("could not find base64-encoded AVD vars in rendered output")
	}
	decoded, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	jsonChecks := []string{
		"flutter_dev",
		"system-images;android-35;google_apis;x86_64",
		"pixel_6",
		"wear_dev",
		"system-images;android-33;google_apis;x86_64",
	}
	for _, want := range jsonChecks {
		if !strings.Contains(string(decoded), want) {
			t.Errorf("decoded AVD JSON missing %q", want)
		}
	}

	var v any
	if err := yaml.Unmarshal([]byte(out), &v); err != nil {
		t.Errorf("rendered cloud-init with AVDs is not valid YAML: %v", err)
	}
}

func TestRenderCloudInit_noAVDs(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:   "d-noavd",
		Hostname:    "d-noavd.desktops.orchael.dev",
		GitHubOwner: "acme",
		AWSRegion:   "us-east-1",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	if strings.Contains(out, "avdmanager") {
		t.Error("avdmanager should be absent when no AVDs are configured")
	}
}

func TestRenderCloudInit_packagesNotPreInstalled(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:            "d-cloud",
		Hostname:             "d-cloud.desktops.orchael.dev",
		GitHubOwner:          "acme",
		PackagesPreInstalled: false,
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// Package list should be present when not pre-installed
	if !strings.Contains(out, "packages:") {
		t.Error("packages: block should be present when PackagesPreInstalled is false")
	}
	if !strings.Contains(out, "  - python3-tomli\n") {
		t.Error("Jammy package bootstrap must install the tomllib fallback dependency")
	}
	if !strings.Contains(out, "package_update:") {
		t.Error("package_update should be present when PackagesPreInstalled is false")
	}

	// Snap nvim install should be present
	if !strings.Contains(out, "snap install nvim") {
		t.Error("snap nvim install should be present when PackagesPreInstalled is false")
	}

	// ai-agent-bridge system daemon must not appear (replaced by bridgectl user service)
	if strings.Contains(out, "ghcr.io/markcallen/ai-agent-bridge") {
		t.Error("ai-agent-bridge Docker pull must be absent (bridge daemon replaced by bridgectl user service)")
	}
	if strings.Contains(out, "systemctl enable ai-agent-bridge") {
		t.Error("must not enable ai-agent-bridge system daemon (replaced by bridgectl user service)")
	}

	// nginx TLS config should be absent (novnc-desktop install handles it)
	if strings.Contains(out, "novnc-desktop-tls.conf") {
		t.Error("nginx TLS config should be absent when PackagesPreInstalled is false")
	}

	// ballast update should not run when packages are not pre-installed (no AMI, no brew)
	if strings.Contains(out, "ballast update") {
		t.Error("ballast update should be absent when PackagesPreInstalled is false")
	}
}

func TestRenderCloudInit_bootstrapTiming(t *testing.T) {
	// Enable Tailscale and Step-CA so all 7 timing markers are exercised.
	cfg := &BootstrapConfig{
		DesktopID:            "d-timing",
		Hostname:             "d-timing.desktops.orchael.dev",
		GitHubOwner:          "acme",
		GitHubSecretPath:     "/desktopctl/acme/github",
		PackagesPreInstalled: true,
		TailscaleSecretPath:  "/desktopctl/acme/tailscale/acme",
		TailscaleNetwork:     "acme",
		StepCAServerDNS:      "ca.acme.internal",
		StepCAFingerprint:    "abc123",
		StepCAProvisioner:    "desktop",
		StepCASecretPath:     "/desktopctl/acme/step-ca/ca.acme.internal",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// All 7 markers must be present, including the optional Tailscale and Step-CA ones.
	// "start" is invoked unquoted in the script-install block; the rest use quoted args.
	if !strings.Contains(out, "desktopctl-ts start") {
		t.Error("missing bootstrap timing marker: start")
	}
	for _, marker := range []string{
		"workspace_ready", "tailscale_ready",
		"certs_issued", "repos_cloned", "services_started", "complete",
	} {
		want := `desktopctl-ts "` + marker + `"`
		if !strings.Contains(out, want) {
			t.Errorf("missing bootstrap timing marker: %s", marker)
		}
	}
	if !strings.Contains(out, "bootstrap-timing.json") {
		t.Error("bootstrap timing file path missing from output")
	}
	if !strings.Contains(out, "/usr/local/bin/desktopctl-ts") {
		t.Error("desktopctl-ts script installation missing from output")
	}
}

func TestRenderCloudInit_preInstalledValidatesNotInstalls(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:            "d-precheck",
		Hostname:             "d-precheck.desktops.orchael.dev",
		GitHubOwner:          "acme",
		GitHubSecretPath:     "/desktopctl/acme/github",
		WorkspacePath:        "/workspace",
		WorkspaceMode:        "efs",
		EFSFileSystemID:      "fs-123",
		EFSAccessPointID:     "fsap-123",
		AWSRegion:            "us-east-1",
		PackagesPreInstalled: true,
		TailscaleNetwork:     "acme-tailnet",
		TailscaleSecretPath:  "/desktopctl/acme/tailscale/acme-tailnet",
		StepCAServerDNS:      "ca.tailnet.ts.net",
		StepCAFingerprint:    "abcdef",
		StepCAProvisioner:    "desktopctl",
		StepCASecretPath:     "/desktopctl/acme/step-ca/ca.tailnet.ts.net",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// Fallback package installs must be absent when AMI pre-bakes them.
	absent := []string{
		"apt-get -o DPkg::Lock::Timeout=600 install -y --no-install-recommends amazon-efs-utils",
		"curl -fsSL https://tailscale.com/install.sh",
		"/opt/desktopctl/apt-with-lock apt-get install -y step-cli",
		"/opt/desktopctl/apt-with-lock dpkg -i /tmp/amazon-cloudwatch-agent.deb",
		"/opt/desktopctl/apt-with-lock apt-get install -y --allow-downgrades --no-install-recommends",
		"/opt/desktopctl/apt-with-lock apt-get install -y --no-install-recommends python3-yaml",
		"/opt/desktopctl/apt-with-lock apt-get install -y --no-install-recommends openssl",
		`wget -q --timeout=60 --tries=3 \`,
	}
	for _, want := range absent {
		if strings.Contains(out, want) {
			t.Errorf("pre-installed AMI should not run fallback install %q", want)
		}
	}

	// Validation messages must replace the install blocks.
	present := []string{
		"ERROR: AMI is missing amazon-efs-utils",
		"ERROR: AMI is missing tailscale",
		"ERROR: AMI is missing tailscaled",
		"ERROR: AMI bridgectl version mismatch",
		"ERROR: AMI is missing step",
		"WARNING: AMI is missing CloudWatch agent",
	}
	for _, want := range present {
		if !strings.Contains(out, want) {
			t.Errorf("pre-installed AMI should include validation message %q", want)
		}
	}
}

func TestRenderCloudInit_nonPreInstalledHasFallbackInstalls(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID:            "d-noprecheck",
		Hostname:             "d-noprecheck.desktops.orchael.dev",
		GitHubOwner:          "acme",
		GitHubSecretPath:     "/desktopctl/acme/github",
		WorkspacePath:        "/workspace",
		WorkspaceMode:        "efs",
		EFSFileSystemID:      "fs-456",
		EFSAccessPointID:     "fsap-456",
		AWSRegion:            "us-east-1",
		PackagesPreInstalled: false,
		TailscaleNetwork:     "acme-tailnet",
		TailscaleSecretPath:  "/desktopctl/acme/tailscale/acme-tailnet",
		StepCAServerDNS:      "ca.tailnet.ts.net",
		StepCAFingerprint:    "abcdef",
		StepCAProvisioner:    "desktopctl",
		StepCASecretPath:     "/desktopctl/acme/step-ca/ca.tailnet.ts.net",
	}

	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}

	// Fallback package installs must be present when AMI does not pre-bake them.
	present := []string{
		"apt-get -o DPkg::Lock::Timeout=600 install -y --no-install-recommends amazon-efs-utils",
		"curl -fsSL https://tailscale.com/install.sh",
		"/opt/desktopctl/apt-with-lock apt-get install -y step-cli",
		"/opt/desktopctl/apt-with-lock dpkg -i /tmp/amazon-cloudwatch-agent.deb",
	}
	for _, want := range present {
		if !strings.Contains(out, want) {
			t.Errorf("non-pre-installed AMI should include fallback install %q", want)
		}
	}
}

func TestRenderCloudInit_dockerEnableGating(t *testing.T) {
	t.Run("packages_pre_installed", func(t *testing.T) {
		cfg := &BootstrapConfig{
			DesktopID:            "d-pre",
			GitHubOwner:          "acme",
			PackagesPreInstalled: true,
		}
		out, err := RenderCloudInit(cfg)
		if err != nil {
			t.Fatalf("RenderCloudInit: %v", err)
		}
		if strings.Contains(out, "systemctl enable docker") {
			t.Error("systemctl enable docker must be absent when PackagesPreInstalled=true (docker is enabled in the AMI)")
		}
		if strings.Contains(out, "systemctl start docker") {
			t.Error("systemctl start docker must be absent when PackagesPreInstalled=true (docker is enabled in the AMI)")
		}
	})

	t.Run("packages_not_pre_installed", func(t *testing.T) {
		cfg := &BootstrapConfig{
			DesktopID:   "d-fresh",
			GitHubOwner: "acme",
		}
		out, err := RenderCloudInit(cfg)
		if err != nil {
			t.Fatalf("RenderCloudInit: %v", err)
		}
		if !strings.Contains(out, "systemctl enable docker") {
			t.Error("systemctl enable docker must be present when PackagesPreInstalled=false")
		}
		if !strings.Contains(out, "systemctl start docker") {
			t.Error("systemctl start docker must be present when PackagesPreInstalled=false")
		}
	})
}

func TestRenderCloudInit_agentProfile(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{
		DesktopID:        "d-profile",
		GitHubOwner:      "markcallen",
		GitHubSecretPath: "/desktopctl/markcallen/github",
		DesktopProfile:   "markcallen/ai-desktop-profile",
	})
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}
	gitHubAuth := strings.Index(out, "# --- retrieve GitHub credentials and configure SSH ---")
	onboarding := strings.Index(out, "# --- suppress Claude Code first-run onboarding")
	profile := strings.Index(out, "# --- install selected desktop profile ---")
	clone := strings.Index(out, "# --- clone repositories ---")
	service := strings.Index(out, "# --- enable and start bridgectl user service ---")
	if gitHubAuth < 0 || onboarding <= gitHubAuth || profile <= onboarding || clone <= profile || service <= clone {
		t.Fatalf("profile installation is not between onboarding and agent startup")
	}
	block := out[profile:clone]
	for _, want := range []string{
		"git@github.com:markcallen/ai-desktop-profile.git",
		"sudo -H -u ubuntu",
		"bash -lc",
		"cd \"$1\"",
		". \"$HOME/.desktop-secrets\"",
		"bash ./install.sh",
		"profile.yaml",
		"install.sh",
		"set -e",
		") || exit 1",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("profile install block missing %q", want)
		}
	}
	if strings.Contains(block, "github_token") || strings.Contains(block, "ssh_private_key") {
		t.Error("profile install block must not embed credentials")
	}
}

func TestRenderCloudInit_tomllibShimWithoutProfile(t *testing.T) {
	for _, preinstalled := range []bool{false, true} {
		out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-jammy", PackagesPreInstalled: preinstalled})
		if err != nil {
			t.Fatal(err)
		}
		shim := strings.Index(out, "if ! /usr/bin/python3 -c 'import tomllib'")
		codex := strings.Index(out, "/opt/desktopctl/codex_home_config.py")
		if shim < 0 || codex <= shim || !strings.Contains(out, "from tomli import TOMLDecodeError, load, loads") {
			t.Fatalf("preinstalled=%v: tomllib shim must be installed before Python configuration helpers", preinstalled)
		}
	}
}

func TestRenderCloudInit_profileRestoresBakedBallastMCP(t *testing.T) {
	for _, preinstalled := range []bool{false, true} {
		out, err := RenderCloudInit(&BootstrapConfig{
			DesktopID:            "d-ballast-profile",
			DesktopProfile:       "markcallen/ai-desktop-profile",
			PackagesPreInstalled: preinstalled,
		})
		if err != nil {
			t.Fatal(err)
		}
		profile := strings.Index(out, "bash ./install.sh")
		setup := strings.Index(out, "/usr/local/bin/ballast setup --target codex")
		status := strings.Index(out, "/usr/local/bin/ballast setup --status --target codex")
		clone := strings.Index(out, "# --- clone repositories ---")
		if preinstalled {
			if profile < 0 || setup <= profile || status <= setup || clone <= status {
				t.Fatal("Ballast MCP restoration must follow the profile installer and precede repository cloning")
			}
			for _, want := range []string{
				"if [ -x /usr/local/bin/ballast ]; then",
				"for codex_home in /home/ubuntu/.codex /home/ubuntu/.config/bridgectl/codex-home; do",
				"CODEX_HOME=\"$codex_home\"",
				"codex: SDLC rules configured",
				"codex: management skill installed $ballast_version",
				"codex: MCP configured",
				"skipping post-profile setup for this older AMI",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("Ballast setup must verify both Codex homes: missing %q", want)
				}
			}
		} else if setup >= 0 || status >= 0 {
			t.Fatal("Ballast setup requires a preinstalled AMI")
		}
	}
}

func TestRenderCloudInit_publicGitHubSources(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{
		DesktopID:           "d-public",
		GitHubOwner:         "acme",
		DesktopProfile:      "acme/profile",
		Repos:               []string{"github.com/acme/app"},
		WorkspacePath:       "/workspace",
		PublicGitHubSources: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"https://github.com/acme/profile.git",
		"https://github.com/${OWNER}/${REPO_NAME}.git",
		"GIT_TERMINAL_PROMPT=0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("public bootstrap missing %q", want)
		}
	}
	if strings.Contains(out, "git@github.com:") {
		t.Error("public bootstrap must not require GitHub SSH authentication")
	}
}

func TestRenderCloudInit_noDesktopProfile(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-default"})
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}
	if strings.Contains(out, "# --- install selected desktop profile ---") {
		t.Fatal("profile install block present with no selection")
	}
}

func TestRenderCloudInit_nestedDesktopProfile(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-role", DesktopProfile: "orchael/crew:profiles/reviewer"})
	if err != nil {
		t.Fatalf("RenderCloudInit: %v", err)
	}
	if !strings.Contains(out, `PROFILE_DIR="$PROFILE_ROOT/profiles/reviewer"`) {
		t.Fatal("nested profile installer directory not selected")
	}
	if !strings.Contains(out, `cd "$1"; if [ -f "$HOME/.desktop-secrets" ]`) {
		t.Fatal("installer must execute from the selected profile directory")
	}
}

func TestRenderCloudInit_rejectsUnsafeDesktopProfile(t *testing.T) {
	if _, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-bad", DesktopProfile: "owner/repo;false"}); err == nil {
		t.Fatal("unsafe profile reference accepted")
	}
}

func TestRenderCloudInitPublicNoVNCOwnsTLSAndGuestPorts(t *testing.T) {
	cfg := &BootstrapConfig{DesktopID: "d-direct", Hostname: "d-123.console.orchael.dev", NoDNS: true, PackagesPreInstalled: true, PublicNoVNC: true, PublicNoVNCHTTP01Handoff: true}
	out, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"desktopctl-setup-public-tls", "ufw allow 8443/tcp", "ufw allow 80/tcp", "desktopctl-setup-public-tls prepare 'd-123.console.orchael.dev'", "listen 80 default_server", "--webroot", "renewal-hooks/deploy"} {
		if !strings.Contains(out, want) {
			t.Errorf("direct noVNC bootstrap missing %q", want)
		}
	}
	for _, obsolete := range []string{"--standalone", "systemctl stop nginx"} {
		if strings.Contains(publicNoVNCTLSScript, obsolete) {
			t.Errorf("public noVNC script contains obsolete bootstrap step %q", obsolete)
		}
	}
	cfg.PublicNoVNCHTTP01Handoff = false
	out, err = RenderCloudInit(cfg)
	if err != nil || !strings.Contains(out, "desktopctl-setup-public-tls automatic 'd-123.console.orchael.dev'") {
		t.Fatal("existing public noVNC callers must retain automatic issuance")
	}
	cfg.Hostname = "bad; reboot"
	if _, err := RenderCloudInit(cfg); err == nil {
		t.Fatal("unsafe direct hostname accepted")
	}
}

func TestRenderCloudInitInstallsFullPublicNoVNCScript(t *testing.T) {
	cfg := &BootstrapConfig{
		DesktopID: "d-direct", Hostname: "d-123.console.orchael.dev",
		NoDNS: true, PackagesPreInstalled: true, PublicNoVNC: true, PublicNoVNCHTTP01Handoff: true,
	}
	rendered, err := RenderCloudInit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		RunCmd []any `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatal(err)
	}
	const opener = "cat >/usr/local/bin/desktopctl-setup-public-tls <<'"
	for _, entry := range doc.RunCmd {
		command, ok := entry.(string)
		if !ok || !strings.HasPrefix(command, opener) {
			continue
		}
		firstLine, contents, _ := strings.Cut(command, "\n")
		delimiter := strings.TrimSuffix(strings.TrimPrefix(firstLine, opener), "'")
		// The shell ends the outer heredoc at the first line matching its delimiter.
		installed, _, found := strings.Cut(contents, "\n"+delimiter+"\n")
		if !found || strings.TrimRight(installed, "\n") != strings.TrimRight(publicNoVNCTLSScript, "\n") {
			t.Fatal("cloud-init installed an incomplete public noVNC script")
		}
		return
	}
	t.Fatal("public noVNC script installation missing from runcmd")
}

func TestPublicNoVNCTLSSelectsDesktopVirtualHost(t *testing.T) {
	for _, location := range []string{
		`location /novnc/ { auth_request /_auth/verify; proxy_pass http://127.0.0.1:6080/; }`,
		`location / { auth_request /_auth/verify; proxy_pass http://127.0.0.1:6080/; proxy_set_header Upgrade $http_upgrade; }`,
	} {
		t.Run(location, func(t *testing.T) {
			dir := t.TempDir()
			site := filepath.Join(dir, "novnc")
			auth := filepath.Join(dir, "auth.json")
			initial := `server {
 listen 80;
 server_name default;
}
server {
 listen 443 ssl;
 listen [::]:443 ssl;
 server_name default;
 ssl_certificate /old/fullchain.pem;
 ssl_certificate_key /old/privkey.pem;
 ` + location + `
 location = /access { proxy_pass http://127.0.0.1:8898/access; }
}`
			if err := os.WriteFile(site, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(auth, []byte(`{"base_url":"https://default:8443"}`), 0600); err != nil {
				t.Fatal(err)
			}
			parts := strings.SplitN(publicNoVNCTLSScript, "python3 - \"$domain\" <<'PY'\n", 2)
			if len(parts) != 2 {
				t.Fatal("TLS configuration Python block not found")
			}
			script := strings.SplitN(parts[1], "\nPY\n", 2)[0]
			script = strings.ReplaceAll(script, "'/etc/nginx/sites-available/novnc'", strconv.Quote(site))
			script = strings.ReplaceAll(script, "'/etc/novnc-auth/config.json'", strconv.Quote(auth))
			command := exec.Command("python3", "-c", script, "d-direct.console.orchael.dev")
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("TLS configuration: %v: %s", err, out)
			}
			out, err := os.ReadFile(site)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"listen 8080;", "listen 8443 ssl;", "listen [::]:8443 ssl;", "server_name d-direct.console.orchael.dev;", "/etc/letsencrypt/live/d-direct.console.orchael.dev/fullchain.pem", "alias /usr/share/novnc/;"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("configured nginx missing %q", want)
				}
			}
			if strings.Contains(string(out), "listen 443") {
				t.Fatal("public noVNC retained the baked HTTPS listener")
			}
			config, err := os.ReadFile(auth)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(config), "https://d-direct.console.orchael.dev:8443") {
				t.Fatal("generation URL does not match the TLS listener")
			}

		})
	}
}

func TestPublicNoVNCShellHandoff(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"bin", "etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/nginx/conf.d", "etc/novnc-auth", "etc/letsencrypt/renewal", "var/lib", "run/lock"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/nginx/sites-available/novnc", "server {\n listen 443 ssl;\n server_name old;\n location / { auth_request /_auth/verify; }\n}\n")
	write("etc/novnc-auth/config.json", "{}")
	for _, name := range []string{"nginx", "ufw", "systemctl", "systemd-run"} {
		write("bin/"+name, "#!/bin/sh\nexit 0\n")
	}
	write("bin/certbot", "#!/bin/sh\ntest \"$1 $2\" = 'certonly --webroot' || exit 2\nprintf '%s\\n' \"$*\" >>\"$TEST_CERTBOT_LOG\"\ntest \"$TEST_FAIL_CERTBOT\" != yes\n")
	script := strings.NewReplacer("/etc/", dir+"/etc/", "/var/", dir+"/var/", "/run/lock/", dir+"/run/lock/").Replace(publicNoVNCTLSScript)
	write("bootstrap", script)
	log := filepath.Join(dir, "certbot")
	run := func(want bool, fail string, args ...string) {
		t.Helper()
		cmd := exec.Command("bash", append([]string{filepath.Join(dir, "bootstrap")}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+":"+os.Getenv("PATH"), "TEST_CERTBOT_LOG="+log, "TEST_FAIL_CERTBOT="+fail)
		output, err := cmd.CombinedOutput()
		if (err == nil) != want {
			t.Fatalf("%s: %v: %s", args[0], err, output)
		}
	}
	missing := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be absent, stat error: %v", path, err)
		}
	}
	domain := "desktop.example.com"
	probe, body := strings.Repeat("a", 64), strings.Repeat("b", 64)
	enabled := filepath.Join(dir, "etc/nginx/sites-enabled/novnc")
	run(true, "", "prepare", domain, "operator@example.com")
	run(false, "", "issue", domain, probe)
	run(false, "", "probe", "different.example.com", probe, body)
	missing(log)
	run(true, "", "probe", domain, probe, body)
	file := filepath.Join(dir, "var/www/desktopctl-acme/.well-known/acme-challenge/desktopctl-"+probe)
	expired := time.Now().Add(-21 * time.Minute)
	if err := os.Chtimes(file, expired, expired); err != nil {
		t.Fatal(err)
	}
	run(false, "", "issue", domain, probe)
	missing(log)
	run(true, "", "probe", domain, probe, body)
	run(true, "", "expire", domain, probe)
	fresh, err := os.ReadFile(file)
	if err != nil || string(fresh) != body {
		t.Fatalf("an old expiration timer removed the refreshed probe: %v", err)
	}
	if err := os.Chtimes(file, expired, expired); err != nil {
		t.Fatal(err)
	}
	run(true, "", "expire", domain, probe)
	missing(file)
	run(true, "", "probe", domain, probe, body)
	run(false, "yes", "issue", domain, probe)
	missing(enabled)
	run(true, "", "issue", domain, probe)
	if _, err := os.Readlink(enabled); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(out), "--server https://acme-v02.api.letsencrypt.org/directory") || !strings.Contains(string(out), "--keep-until-expiring") {
		t.Fatalf("expected production issuance to reuse an existing production certificate: %v", err)
	}
	write("etc/letsencrypt/renewal/"+domain+".conf", "server = https://acme-staging-v02.api.letsencrypt.org/directory\n")
	run(true, "", "issue", domain, probe)
	out, err = os.ReadFile(log)
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "--force-renewal") {
		t.Fatalf("expected production issuance to replace the staging lineage: %v", err)
	}
	run(true, "", "cleanup", domain, probe)
	missing(file)
	run(false, "", "issue", domain, probe)
}
