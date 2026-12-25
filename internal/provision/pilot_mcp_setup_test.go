package provision

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func useFakeCodex(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/usr/bin/python3
import os
from pathlib import Path
import sys

path = Path(os.environ["CODEX_HOME"]) / "config.toml"
text = path.read_text() if path.exists() else ""
if os.environ.get("FAIL_CODEX") == "1":
    print("invalid fixture config", file=sys.stderr)
    raise SystemExit(2)
if sys.argv[1:4] == ["mcp", "remove", "pilot"]:
    text = text.replace('[mcp_servers.pilot]\ncommand = "old"\n', '')
    text = text.replace('pilot = { command = "old" }\n', '')
elif sys.argv[1:3] == ["mcp", "add"]:
    inline = 'mcp_servers = { ballast = { command = "ballast" } }'
    if inline in text:
        text = text.replace(inline, 'mcp_servers = { ballast = { command = "ballast" } , pilot = { command = "/usr/local/bin/desktopctl-pilot-mcp-setup", args = ["--launch"], env = { PILOT_HEADLESS = "false" } } }')
    else:
        text += '\n[mcp_servers.pilot]\ncommand = "/usr/local/bin/desktopctl-pilot-mcp-setup"\nargs = ["--launch"]\n[mcp_servers.pilot.env]\nPILOT_HEADLESS = "false"\n'
else:
    raise SystemExit("unexpected fake Codex arguments")
path.write_text(text)
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func TestPilotMCPSetupReportsCodexError(t *testing.T) {
	useFakeCodex(t)
	t.Setenv("FAIL_CODEX", "1")
	home := t.TempDir()
	cmd := exec.Command("python3", "pilot_mcp_setup.py", "--home", home)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "invalid fixture config") || !strings.Contains(string(out), filepath.Join(home, ".codex/config.toml")) {
		t.Fatalf("missing useful Codex diagnostic: %v: %s", err, out)
	}
}

func TestPilotMCPSetupPreservesOtherServersAndApprovesTools(t *testing.T) {
	useFakeCodex(t)
	home := t.TempDir()
	codexPaths := []string{
		filepath.Join(home, ".codex/config.toml"),
		filepath.Join(home, ".config/bridgectl/codex-home/config.toml"),
	}
	for _, path := range codexPaths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		initial := "model = \"gpt-5\"\n[mcp_servers.pilot]\ncommand = \"old\"\n[mcp_servers.ballast]\ncommand = \"ballast\"\n[mcp_servers.\"pilot.custom\"]\ncommand = \"other\"\n[[tools]]\ntype = \"mcp\"\n"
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
			`command = "ballast"`, `model = "gpt-5"`, `command = "other"`, `type = "mcp"`,
			`default_tools_approval_mode = "approve"`, `PILOT_HEADLESS = "false"`,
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

func TestPilotMCPSetupHandlesValidCodexForms(t *testing.T) {
	useFakeCodex(t)
	for _, tc := range []struct {
		name    string
		initial string
	}{
		{"missing config", ""},
		{"root settings only", "model = \"gpt-5\"\n"},
		{"inline server map", "model = \"gpt-5\"\nmcp_servers = { ballast = { command = \"ballast\" } }\n"},
		{"inline pilot and multiline string", "message = '''\n[mcp_servers.pilot]\n'''\n[mcp_servers]\npilot = { command = \"old\" }\nballast = { command = \"ballast\" }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, ".codex/config.toml")
			if tc.initial != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.initial), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("python3", "pilot_mcp_setup.py", "--home", home)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("setup: %v: %s", err, out)
			}
			cmd = exec.Command("python3", "pilot_mcp_setup.py", "--home", home, "--status")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("status: %v: %s", err, out)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.initial != "" && !strings.Contains(string(content), strings.Split(tc.initial, "\n")[0]) {
				t.Fatalf("lost unrelated configuration: %s", content)
			}
		})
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

func TestPilotMCPLauncherUsesSessionDisplayOrDetector(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	detector := filepath.Join(bin, "detect-display")
	detectScript := "#!/bin/sh\nmkdir -p \"$HOME/.config/bridgectl\"\nprintf 'DISPLAY=:7\\n' >\"$HOME/.config/bridgectl/display.env\"\n"
	if err := os.WriteFile(detector, []byte(detectScript), 0700); err != nil {
		t.Fatal(err)
	}
	npx := filepath.Join(bin, "npx")
	if err := os.WriteFile(npx, []byte("#!/bin/sh\nprintf '%s|%s|%s\\n' \"$DISPLAY\" \"$PILOT_HEADLESS\" \"$*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		display string
		want    string
	}{
		{"session display", ":9", ":9|false|-y @everydaydevopsio/pilot@0.7.1"},
		{"detected display", "", ":7|false|-y @everydaydevopsio/pilot@0.7.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("python3", "-c", "import pathlib, pilot_mcp_setup; pilot_mcp_setup.PILOT_BIN = pathlib.Path('missing'); pilot_mcp_setup.launch(pathlib.Path('"+detector+"'))")
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH")}
			if tc.display != "" {
				cmd.Env = append(cmd.Env, "DISPLAY="+tc.display)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.want {
				t.Fatalf("launch: %v: got %q, want %q", err, out, tc.want)
			}
		})
	}
}

func TestPilotMCPConcurrentDisplayDetection(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "npx"), []byte("#!/bin/sh\nprintf '%s\\n' \"$DISPLAY\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	detector, err := filepath.Abs("pilot_display_detect.sh")
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan string, 12)
	for i := 0; i < 12; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			cmd := exec.Command("python3", "-c", "import pathlib, pilot_mcp_setup; pilot_mcp_setup.PILOT_BIN = pathlib.Path('missing'); pilot_mcp_setup.launch(pathlib.Path('"+detector+"'))")
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if err != nil {
				results <- err.Error() + ": " + string(out)
				return
			}
			results <- strings.TrimSpace(string(out))
		}()
	}
	group.Wait()
	close(results)
	valid := regexp.MustCompile(`^:[0-9]+$`)
	for result := range results {
		if !valid.MatchString(result) {
			t.Fatalf("invalid display from concurrent launch: %q", result)
		}
	}
}

func TestRenderCloudInitConfiguresPilotWithAndWithoutProfile(t *testing.T) {
	for _, baked := range []bool{false, true} {
		for _, profileName := range []string{"", "markcallen/ai-desktop-profile"} {
			out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-pilot", DesktopProfile: profileName, PackagesPreInstalled: baked})
			if err != nil {
				t.Fatal(err)
			}
			profile := strings.Index(out, "bash ./install.sh")
			detector := strings.Index(out, "cat >/usr/local/bin/bridgectl-detect-display")
			pilot := strings.Index(out, "/usr/local/bin/desktopctl-pilot-mcp-setup --home /home/ubuntu")
			clone := strings.Index(out, "# --- clone repositories ---")
			if detector < 0 || pilot <= detector || clone <= pilot || !strings.Contains(out, "default_tools_approval_mode") {
				t.Fatalf("baked=%v profile=%q: cloud-init must install and verify Pilot before cloning", baked, profileName)
			}
			if !strings.Contains(out, "# --- keep shared Pilot MCP available with or without a desktop profile ---\n  - |\n    (\n    set -e") || !strings.Contains(out, "--home /home/ubuntu --status || exit 1\n    ) || exit 1") {
				t.Fatalf("baked=%v profile=%q: Pilot setup must keep errexit inside a subshell", baked, profileName)
			}
			if profileName != "" && (profile < 0 || detector <= profile) {
				t.Fatalf("baked=%v: cloud-init must restore Pilot after the selected profile", baked)
			}
		}
	}
}

func TestRenderCloudInitPilotSetupStopsOnInstallFailure(t *testing.T) {
	out, err := RenderCloudInit(&BootstrapConfig{DesktopID: "d-pilot"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		RunCmd []any `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	var block string
	for _, command := range doc.RunCmd {
		if script, ok := command.(string); ok && strings.Contains(script, "cat >/usr/local/bin/bridgectl-detect-display") {
			block = script
			break
		}
	}
	if block == "" {
		t.Fatal("missing Pilot cloud-init block")
	}
	block = strings.Replace(block, "cat >/usr/local/bin/bridgectl-detect-display", "cat >/dev/full", 1)
	block = strings.Replace(block, "cat >/usr/local/bin/desktopctl-pilot-mcp-setup", "cat >/dev/null", 1)
	block = strings.ReplaceAll(block, "chmod 0755 /usr/local/bin/bridgectl-detect-display", "true")
	block = strings.ReplaceAll(block, "chmod 0755 /usr/local/bin/desktopctl-pilot-mcp-setup", "true")
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "sudo -H -u ubuntu ") {
			lines[i] = "true"
		}
	}
	cmd := exec.Command("bash", "-c", strings.Join(lines, "\n"))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("Pilot cloud-init ignored detector installation failure: %s", out)
	}
}
