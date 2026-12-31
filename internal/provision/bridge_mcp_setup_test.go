package provision

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBridgeMCPSetupPreservesConfigAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	for _, relative := range []string{".codex/config.toml", ".config/bridgectl/codex-home/config.toml"} {
		path := filepath.Join(home, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("model = \"gpt-5\"\n[mcp_servers.ballast]\ncommand = \"ballast\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claudePath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudePath, []byte(`{"hasCompletedOnboarding":true,"mcpServers":{"pilot":{"command":"pilot"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for index, args := range [][]string{{"--status"}, {}, {}, {"--status"}} {
		commandArgs := append([]string{"bridge_mcp_setup.py", "--home", home, "--environment", "prod"}, args...)
		out, err := exec.Command("python3", commandArgs...).CombinedOutput()
		if index == 0 {
			if err == nil || !strings.Contains(string(out), "not configured") {
				t.Fatalf("missing registration should fail status: %v: %s", err, out)
			}
			continue
		}
		if err != nil || !strings.Contains(string(out), "configured in both") {
			t.Fatalf("setup %v: %v: %s", args, err, out)
		}
	}
	for _, relative := range []string{".codex/config.toml", ".config/bridgectl/codex-home/config.toml"} {
		data, err := os.ReadFile(filepath.Join(home, relative))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"model = \"gpt-5\"", "command = \"ballast\"", "mcp_oauth_credentials_store = \"file\"", "[mcp_servers.orchael-bridge]", "https://bridge.orchael.com/mcp"} {
			if !strings.Contains(string(data), want) {
				t.Fatalf("%s lacks %q", relative, want)
			}
		}
		if strings.Count(string(data), "[mcp_servers.orchael-bridge]") != 1 {
			t.Fatalf("duplicate Bridge registration in %s", relative)
		}
	}
	data, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	servers := config["mcpServers"].(map[string]any)
	bridge := servers["orchael-bridge"].(map[string]any)
	if config["hasCompletedOnboarding"] != true || servers["pilot"] == nil || bridge["type"] != "http" || bridge["url"] != "https://bridge.orchael.com/mcp" {
		t.Fatalf("Claude config lost settings or has wrong endpoint: %s", data)
	}
}

func TestBridgeMCPSetupRejectsConcurrentClaudeConfigChange(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"pilot":{"command":"pilot"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code := `
import pathlib
import sys
from unittest.mock import patch
import bridge_mcp_setup as setup

path = pathlib.Path(sys.argv[1])
original_mkstemp = setup.tempfile.mkstemp
def concurrent_write(*args, **kwargs):
    path.write_text('{"concurrent":true}', encoding="utf-8")
    return original_mkstemp(*args, **kwargs)
with patch.object(setup.tempfile, "mkstemp", side_effect=concurrent_write):
    try:
        setup.claude_config(path, setup.URLS["prod"], False)
    except ValueError as error:
        assert "changed during setup" in str(error)
    else:
        raise AssertionError("concurrent update was overwritten")
`
	out, err := exec.Command("python3", "-c", code, path).CombinedOutput()
	if err != nil {
		t.Fatalf("concurrent setup: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"concurrent":true}` {
		t.Fatalf("concurrent update lost: %v: %s", err, data)
	}
}

func TestBridgeMCPSetupRejectsConflictingEndpoint(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".codex/config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := "[mcp_servers.orchael-bridge]\nurl = \"https://bridge.orchael.dev/mcp\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("python3", "bridge_mcp_setup.py", "--home", home, "--environment", "prod").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "different configuration") {
		t.Fatalf("expected conflict: %v: %s", err, out)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != original {
		t.Fatalf("conflict changed existing config: %v: %s", err, current)
	}
}

func TestBridgeMCPSetupAddsFileStoreToExistingRegistration(t *testing.T) {
	home := t.TempDir()
	for _, relative := range []string{".codex/config.toml", ".config/bridgectl/codex-home/config.toml"} {
		path := filepath.Join(home, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[mcp_servers.orchael-bridge]\nurl = \"https://bridge.orchael.com/mcp\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{}, {"--status"}} {
		out, err := exec.Command("python3", append([]string{"bridge_mcp_setup.py", "--home", home, "--environment", "prod"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("setup %v: %v: %s", args, err, out)
		}
	}
	for _, relative := range []string{".codex/config.toml", ".config/bridgectl/codex-home/config.toml"} {
		data, err := os.ReadFile(filepath.Join(home, relative))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(data), "mcp_oauth_credentials_store = \"file\"\n") {
			t.Fatalf("file store missing from %s: %s", relative, data)
		}
	}
}

func TestBridgeMCPSetupPreservesInlineMap(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".codex/config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := "model = \"gpt-5\"\nmcp_servers = { pilot = { command = \"#pilot}\" } } # example: {}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("python3", "bridge_mcp_setup.py", "--home", home, "--environment", "prod").CombinedOutput()
	if err != nil {
		t.Fatalf("inline-map setup: %v: %s", err, out)
	}
	current, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(current), `pilot = { command = "#pilot}" }`) || !strings.Contains(string(current), `orchael-bridge = { url = "https://bridge.orchael.com/mcp" }`) || !strings.Contains(string(current), `model = "gpt-5"`) || !strings.Contains(string(current), `# example: {}`) {
		t.Fatalf("inline-map setup lost config: %v: %s", err, current)
	}
}

func TestBridgeMCPSetupPreservesMultilineRootString(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".codex/config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := "note = \"\"\"\n[looks.like.table]\n\"\"\"\n[mcp_servers.pilot]\ncommand = \"pilot\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("python3", "bridge_mcp_setup.py", "--home", home, "--environment", "prod").CombinedOutput()
	if err != nil {
		t.Fatalf("multiline setup: %v: %s", err, out)
	}
	current, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(current), original) || !strings.HasPrefix(string(current), "mcp_oauth_credentials_store = \"file\"\n") {
		t.Fatalf("multiline setup lost config: %v: %s", err, current)
	}
}

func TestBridgeMCPSetupRejectsConcurrentCodexConfigChange(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".codex/config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("model = \"gpt-5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := `
import pathlib
import sys
from unittest.mock import patch
import bridge_mcp_setup as setup

path = pathlib.Path(sys.argv[1])
original_mkstemp = setup.tempfile.mkstemp
def concurrent_write(*args, **kwargs):
    path.write_text('concurrent = true', encoding="utf-8")
    return original_mkstemp(*args, **kwargs)
with patch.object(setup.tempfile, "mkstemp", side_effect=concurrent_write):
    try:
        setup.codex_config(path, setup.URLS["prod"], False)
    except ValueError as error:
        assert "changed during setup" in str(error)
    else:
        raise AssertionError("concurrent update was overwritten")
`
	out, err := exec.Command("python3", "-c", code, path).CombinedOutput()
	if err != nil {
		t.Fatalf("concurrent setup: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "concurrent = true" {
		t.Fatalf("concurrent update lost: %v: %s", err, data)
	}
}

func TestRenderCloudInitRegistersBridgeMCPAfterProfile(t *testing.T) {
	for _, scenario := range []struct {
		desktopEnv string
		bridgeEnv  string
		want       string
	}{
		{desktopEnv: "dev", want: "dev"},
		{desktopEnv: "prod", want: "prod"},
		{desktopEnv: "dev", bridgeEnv: "prod", want: "prod"},
	} {
		out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-bridge", Environment: scenario.desktopEnv, BridgeMCPEnvironment: scenario.bridgeEnv, DesktopProfile: "markcallen/profile"})
		if err != nil {
			t.Fatal(err)
		}
		profile := strings.Index(out, "bash ./install.sh")
		bridge := strings.Index(out, "cat >/usr/local/bin/desktopctl-bridge-mcp-setup")
		clone := strings.Index(out, "# --- clone repositories ---")
		if profile < 0 || bridge <= profile || clone <= bridge {
			t.Fatalf("%s: Bridge setup must follow profile and precede repository clones", scenario.desktopEnv)
		}
		var doc struct {
			RunCmd []any `yaml:"runcmd"`
		}
		if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatal(err)
		}
		want := "--environment " + scenario.want + " --status || exit 1"
		if !strings.Contains(out, want) || !strings.Contains(out, "--home /home/ubuntu --environment "+scenario.want+" || exit 1") {
			t.Fatalf("%s: Bridge setup or status missing", scenario.desktopEnv)
		}
	}
}
