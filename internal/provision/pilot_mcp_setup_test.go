package provision

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPilotMCPSetupPreservesOtherServersAndApprovesTools(t *testing.T) {
	home := t.TempDir()
	codexPaths := []string{
		filepath.Join(home, ".codex/config.toml"),
		filepath.Join(home, ".config/bridgectl/codex-home/config.toml"),
	}
	for _, path := range codexPaths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		initial := "model = \"gpt-5\"\n[mcp_servers.pilot]\ncommand = \"old\"\n[mcp_servers.ballast]\ncommand = \"ballast\"\n"
		if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
			t.Fatal(err)
		}
	}
	claudeConfig := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeConfig, []byte(`{"hasCompletedOnboarding":true,"mcpServers":{"ballast":{"command":"ballast"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		cmd := exec.Command("python3", "pilot_mcp_setup.py", "--home", home)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("setup %d: %v: %s", i, err, out)
		}
		want := "Pilot MCP updated"
		if i == 1 {
			want = "Pilot MCP already configured"
		}
		if !strings.Contains(string(out), want) {
			t.Fatalf("setup %d: %s", i, out)
		}
	}
	cmd := exec.Command("python3", "pilot_mcp_setup.py", "--home", home, "--status")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("status: %v: %s", err, out)
	}
	for _, path := range codexPaths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`command = "ballast"`, `model = "gpt-5"`, `@everydaydevopsio/pilot@0.7.1`,
			`default_tools_approval_mode = "approve"`, `PILOT_HEADLESS = "false"`, `required = true`,
		} {
			if !strings.Contains(string(content), want) {
				t.Fatalf("%s missing %q", path, want)
			}
		}
	}
	for _, path := range []string{claudeConfig, filepath.Join(home, ".claude/settings.json")} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(content, &value); err != nil {
			t.Fatal(err)
		}
		if path == claudeConfig {
			if value["hasCompletedOnboarding"] != true || !strings.Contains(string(content), `"ballast"`) {
				t.Fatal("Claude settings lost existing data")
			}
		} else if !strings.Contains(string(content), `"mcp__pilot__*"`) {
			t.Fatal("Pilot tools are not approved for Claude")
		}
		if path == claudeConfig && !strings.Contains(string(content), `"PILOT_HEADLESS": "false"`) {
			t.Fatal("Pilot must default to visible Chrome")
		}
	}
}

func TestPilotMCPSetupRejectsSymlink(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(outside, []byte("model = \"safe\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".codex/config.toml")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "pilot_mcp_setup.py", "--home", home)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "refusing symlinked") {
		t.Fatalf("expected symlink rejection: %v: %s", err, out)
	}
	content, err := os.ReadFile(outside)
	if err != nil || string(content) != "model = \"safe\"\n" {
		t.Fatalf("target changed: %v: %s", err, content)
	}
}

func TestRenderCloudInitRestoresPilotAfterProfile(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-pilot", DesktopProfile: "markcallen/ai-desktop-profile", PackagesPreInstalled: true})
	if err != nil {
		t.Fatal(err)
	}
	profile := strings.Index(out, "bash ./install.sh")
	pilot := strings.Index(out, "/opt/desktopctl/pilot_mcp_setup.py --home /home/ubuntu")
	clone := strings.Index(out, "# --- clone repositories ---")
	if profile < 0 || pilot <= profile || clone <= pilot || !strings.Contains(out, "default_tools_approval_mode") {
		t.Fatal("cloud-init must restore and verify Pilot after profile installation")
	}
}
