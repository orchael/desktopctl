package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/orchael/desktopctl/internal/store"
)

// Exercise the generated remote script with dummy credentials and commands;
// no AWS requests or real user services are involved.
func TestSecretsReloadRuntime(t *testing.T) {
	for _, tc := range []struct {
		name          string
		aws           string
		fail          bool
		manualAuth    bool
		splitHomes    bool
		inactive      bool
		separated     bool
		savedAgent    bool
		preserveAgent bool
		shellValue    string
	}{
		{name: "rotates-all-surfaces"},
		{name: "preserves-untracked-agent-surface", preserveAgent: true, aws: `printf '%s' '{"NEW_KEY":"new"}'`},
		{name: "separates-agent-and-desktop-secrets", separated: true, aws: `if [ "$6" = /test/agents ]; then
  printf '%s' '{"CODEX_AUTH":{"auth_mode":"chatgpt","tokens":{"access_token":"new-access","refresh_token":"new-refresh"}},"OPENAI_API_KEY":"agent-value","AGENT_ONLY":"agent"}'
else
  printf '%s' '{"OPENAI_API_KEY":"desktop-value","DESKTOP_ONLY":"desktop","NEW_KEY":"new"}'
fi`},
		{name: "refreshes-saved-agent-with-minimal-config", savedAgent: true, separated: true, aws: `if [ "$6" = /test/agents ]; then
  printf '%s' '{"CODEX_AUTH":{"auth_mode":"chatgpt","tokens":{"access_token":"new-access","refresh_token":"new-refresh"}},"OPENAI_API_KEY":"agent-value","AGENT_ONLY":"agent"}'
else
  printf '%s' '{"OPENAI_API_KEY":"desktop-value","DESKTOP_ONLY":"desktop","NEW_KEY":"new"}'
fi`},
		{name: "accepts-native-api-seed", aws: `printf '%s' '{"CODEX_AUTH":{"auth_mode":"apikey","OPENAI_API_KEY":"new-key"},"NEW_KEY":"new"}'`},
		{name: "accepts-legacy-account-seed", aws: `printf '%s' '{"CODEX_AUTH":{"tokens":{"access_token":"new-access","refresh_token":"new-refresh"}},"NEW_KEY":"new"}'`},
		{name: "accepts-api-key-without-seed", aws: `printf '%s' '{"OPENAI_API_KEY":"new-api-key","NEW_KEY":"new"}'`},
		{name: "reports-preserved-inactive-service", inactive: true},
		{name: "interactive-shell-preserves-literal-secret", aws: "printf '%s' '{\"NEW_KEY\":\"wow!missing_event$literal\"}'", shellValue: "wow!missing_event$literal"},
		{name: "rotates-overridden-homes-from-every-surface", splitHomes: true},
		{name: "fetch-failure-preserves-credentials", aws: "exit 1", fail: true},
		{name: "malformed-json-preserves-credentials", aws: "printf '%s' '{broken'", fail: true},
		{name: "empty-json-preserves-credentials", aws: "printf '%s' '{}'", fail: true},
		{name: "partial-fetch-preserves-credentials", aws: "if [ \"$6\" = /test/second ]; then exit 1; fi\nprintf '%s' '{\"NEW_KEY\":\"new\"}'", fail: true},
		{name: "tilde-home-rejected-before-replacement", aws: "printf '%s' '{\"CODEX_HOME\":\"~/codex\",\"NEW_KEY\":\"new\"}'", fail: true},
		{name: "relative-home-rejected-before-replacement", aws: "printf '%s' '{\"CODEX_HOME\":\"codex\",\"NEW_KEY\":\"new\"}'", fail: true},
		{name: "unrelated-secrets-preserve-manual-login", aws: "printf '%s' '{\"NEW_KEY\":\"new\"}'", manualAuth: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.Chmod(home, 0700); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			write := func(path, contents string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), mode); err != nil {
					t.Fatal(err)
				}
			}
			agents := filepath.Join(home, ".config/bridgectl/agents.env")
			shell := filepath.Join(home, ".desktop-secrets")
			auth := filepath.Join(home, ".config/bridgectl/codex-home/auth.json")
			write(agents, "CODEX_AUTH='old'\nREMOVED_KEY='old'\n", 0o600)
			write(shell, "export CODEX_AUTH='old'\n", 0o600)
			write(auth, `{"tokens":{"access_token":"refreshed"}}`, 0o600)
			authFiles := []string{auth}
			if tc.splitHomes {
				for _, surface := range []string{agents, filepath.Join(home, ".config/environment.d/desktop-secrets.conf"), shell} {
					dir := filepath.Join(home, "private-"+filepath.Base(surface))
					write(surface, "CODEX_AUTH='old'\nCODEX_HOME='"+dir+"'\n", 0o600)
					cache := filepath.Join(dir, "auth.json")
					write(cache, `{"tokens":{"access_token":"refreshed"}}`, 0o600)
					authFiles = append(authFiles, cache)
				}
			}
			if tc.manualAuth {
				write(agents, "REMOVED_KEY='old'\n", 0o600)
				write(shell, "export REMOVED_KEY='old'\n", 0o600)
			}
			aws := "#!/bin/sh\nprintf '%s' '{\"CODEX_AUTH\":{\"auth_mode\":\"chatgpt\",\"tokens\":{\"access_token\":\"new-access\",\"refresh_token\":\"new-refresh\"}},\"NEW_KEY\":\"new\"}'\n"
			if tc.aws != "" {
				aws = "#!/bin/sh\n" + tc.aws + "\n"
			}
			write(filepath.Join(bin, "aws"), aws, 0o700)
			systemctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/service-calls\"\n"
			systemctl += "if [ \"$2\" = show ]; then printf 'loaded\\n'; fi\n"
			if tc.inactive {
				systemctl += "if [ \"$2\" = is-active ]; then exit 3; fi\n"
			}
			write(filepath.Join(bin, "systemctl"), systemctl, 0o700)
			agentPath := "/test/agents"
			if tc.preserveAgent {
				agentPath = ""
			}
			desktopPaths := []string{"/test/second"}
			replaceAgent := !tc.preserveAgent
			if tc.savedAgent {
				d := &store.Desktop{Secrets: []string{agentPath, "/test/second"}, AgentSecretPath: &agentPath}
				agentPath, desktopPaths, replaceAgent = explicitReloadSecretPaths(d, "", d.Secrets)
			}
			c := exec.Command("bash", "-c", buildSecretsReloadScript(agentPath, desktopPaths, "us-east-2", replaceAgent))
			c.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"))
			out, err := c.CombinedOutput()
			if tc.fail {
				if err == nil {
					t.Fatalf("fetch failure reported success: %s", out)
				}
				for _, path := range []string{agents, shell, auth} {
					b, e := os.ReadFile(path)
					want := "old"
					if path == auth {
						want = "refreshed"
					}
					if e != nil || !strings.Contains(string(b), want) {
						t.Fatalf("changed %s on fetch failure", path)
					}
				}
				if _, e := os.Stat(filepath.Join(home, "service-calls")); !os.IsNotExist(e) {
					t.Fatal("touched service before all credentials fetched")
				}
				return
			}
			if err != nil {
				t.Fatalf("reload: %v: %s", err, out)
			}
			if tc.shellValue != "" {
				check := exec.Command("bash", "--noprofile", "--norc", "-ic", `set -H; source "$HOME/.desktop-secrets"; printf '%s' "$NEW_KEY"`)
				check.Env = c.Env
				value, e := check.Output()
				if e != nil || string(value) != tc.shellValue {
					t.Fatalf("interactive shell changed dummy secret: %q; error: %v", value, e)
				}
			}
			for _, path := range []string{agents, shell, filepath.Join(home, ".config/environment.d/desktop-secrets.conf")} {
				b, e := os.ReadFile(path)
				if tc.preserveAgent && path == agents {
					if e != nil || !strings.Contains(string(b), "CODEX_AUTH='old'") || !strings.Contains(string(b), "REMOVED_KEY='old'") || strings.Contains(string(b), "NEW_KEY") {
						t.Fatalf("untracked agent surface was not preserved: %s", path)
					}
					continue
				}
				if tc.separated {
					contents := string(b)
					if path == agents {
						if e != nil || !strings.Contains(contents, `AGENT_ONLY="agent"`) || !strings.Contains(contents, `OPENAI_API_KEY="agent-value"`) || strings.Contains(contents, "DESKTOP_ONLY") || strings.Contains(contents, "desktop-value") {
							t.Fatalf("agent credentials crossed source boundary: %s", path)
						}
					} else if e != nil || !strings.Contains(contents, `DESKTOP_ONLY="desktop"`) || !strings.Contains(contents, `OPENAI_API_KEY="desktop-value"`) || strings.Contains(contents, "AGENT_ONLY") || strings.Contains(contents, "agent-value") {
						t.Fatalf("desktop credentials crossed source boundary: %s", path)
					}
					continue
				}
				if e != nil || !strings.Contains(string(b), "NEW_KEY") || strings.Contains(string(b), "REMOVED_KEY") {
					t.Fatalf("credential surface not rotated: %s", path)
				}
				if tc.name == "accepts-api-key-without-seed" && (strings.Contains(string(b), "CODEX_AUTH=") || !strings.Contains(string(b), `OPENAI_API_KEY="new-api-key"`)) {
					t.Fatalf("API-key-only snapshot must omit the old seed: %s", path)
				}
				info, _ := os.Stat(path)
				if info.Mode().Perm() != 0o600 {
					t.Fatalf("unsafe permissions: %s", path)
				}
			}
			if _, e := os.Stat(auth); tc.manualAuth {
				if e != nil {
					t.Fatal("unrelated reload deleted manual login")
				}
			} else if !os.IsNotExist(e) {
				t.Fatal("managed auth cache was not invalidated")
			}
			if !tc.manualAuth {
				for _, cache := range authFiles {
					if _, e := os.Stat(cache); !os.IsNotExist(e) {
						t.Fatalf("prior auth cache was not invalidated: %s", cache)
					}
				}
			}
			calls, _ := os.ReadFile(filepath.Join(home, "service-calls"))
			stop, start := strings.Index(string(calls), "stop bridgectl"), strings.Index(string(calls), "start bridgectl")
			if tc.inactive {
				if stop >= 0 || start >= 0 || !strings.Contains(string(out), "Bridge was inactive and remains stopped") {
					t.Fatalf("inactive state must be preserved and reported: %s; calls: %s", out, calls)
				}
				return
			}
			if stop < 0 || start <= stop {
				t.Fatalf("must stop old providers then start with new creds: %s", calls)
			}
		})
	}
}

// Capture all credential contents, directory/file modes and symlink targets,
// excluding the dummy systemctl log used to distinguish reads from mutations.
func reloadRuntimeSnapshot(t *testing.T, home string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if filepath.Base(path) == "service-calls" {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		content := ""
		if info.Mode()&os.ModeSymlink != 0 {
			content, err = os.Readlink(path)
		} else if info.Mode().IsRegular() {
			var data []byte
			data, err = os.ReadFile(path)
			content = string(data)
		}
		if err != nil {
			return err
		}
		result[path] = fmt.Sprintf("%v:%s", info.Mode(), content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSecretsReloadPreflightPreservesRuntime(t *testing.T) {
	for _, scenario := range []string{
		"public-managed-directory", "public-native-directory", "public-explicit-directory",
		"public-auth-file", "auth-file-symlink", "auth-file-hardlink", "auth-file-directory", "auth-home-file",
		"nfs-auth-directory", "nfs-bind-mounted-auth-file", "unknown-auth-filesystem",
		"foreign-owner", "unknown-unit", "unit-query-failed", "loaded-unit-unknown-active-state",
		"malformed-auth-seed", "incomplete-auth-seed", "empty-auth-object", "invalid-token-type",
		"empty-auth-seed", "whitespace-auth-seed", "multiline-whitespace-auth-seed",
		"secret-path-mimics-codex-home-category",
	} {
		t.Run(scenario, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			if err := os.Chmod(home, 0700); err != nil {
				t.Fatal(err)
			}
			write := func(path, contents string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), mode); err != nil {
					t.Fatal(err)
				}
			}
			authDir := filepath.Join(home, ".config/bridgectl/codex-home")
			authFile := filepath.Join(authDir, "auth.json")
			write(authFile, `{"tokens":{"access_token":"preserve-refreshed"}}`, 0o600)
			write(filepath.Join(home, ".config/bridgectl/agents.env"), "CODEX_AUTH='old'\n", 0o600)
			write(filepath.Join(home, ".config/environment.d/desktop-secrets.conf"), "CODEX_AUTH='old'\n", 0o600)
			write(filepath.Join(home, ".desktop-secrets"), "export CODEX_AUTH='old'\n", 0o600)
			write(filepath.Join(home, ".bashrc"), "# preserve shell configuration\n", 0o600)
			secret := `{"CODEX_AUTH":{"auth_mode":"chatgpt","tokens":{"access_token":"new-access","refresh_token":"new-refresh"}}}`
			secretPath := "/test/agents"
			awsScript := "#!/bin/sh\nprintf '%s' '" + secret + "'\n"
			loadState, serviceExit := "loaded", "0"
			activeExit := "0"
			mountInfoPath := ""
			switch scenario {
			case "public-managed-directory":
				if err := os.Chmod(authDir, 0o755); err != nil {
					t.Fatal(err)
				}
			case "public-native-directory", "public-explicit-directory":
				dir := filepath.Join(home, ".codex")
				if scenario == "public-explicit-directory" {
					dir = filepath.Join(home, "explicit-codex")
					write(filepath.Join(home, ".desktop-secrets"), "export CODEX_AUTH='old'\nexport CODEX_HOME='"+dir+"'\n", 0o600)
				}
				write(filepath.Join(dir, "auth.json"), "preserve-native", 0o600)
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			case "public-auth-file":
				if err := os.Chmod(authFile, 0o644); err != nil {
					t.Fatal(err)
				}
			case "auth-file-symlink":
				target := filepath.Join(home, "preserve-auth-target")
				if err := os.Rename(authFile, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, authFile); err != nil {
					t.Fatal(err)
				}
			case "auth-file-hardlink":
				if err := os.Link(authFile, filepath.Join(home, "preserve-linked-auth")); err != nil {
					t.Fatal(err)
				}
			case "nfs-auth-directory", "nfs-bind-mounted-auth-file", "unknown-auth-filesystem":
				mountInfoPath = filepath.Join(home, "synthetic-mountinfo")
				mountPoint := authDir
				if scenario == "nfs-bind-mounted-auth-file" {
					mountPoint = authFile
				}
				mountInfo := "1 0 0:1 / / rw - ext4 /dev/root rw\n2 1 0:2 / " + mountPoint + " rw - nfs4 server:/export rw\n"
				if scenario == "unknown-auth-filesystem" {
					mountInfo = ""
				}
				write(mountInfoPath, mountInfo, 0o600)
			case "auth-file-directory":
				if err := os.Rename(authFile, filepath.Join(home, "preserve-auth")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(authFile, 0o700); err != nil {
					t.Fatal(err)
				}
			case "auth-home-file":
				if err := os.Rename(authDir, filepath.Join(home, "preserve-auth-dir")); err != nil {
					t.Fatal(err)
				}
				write(authDir, "preserve-ordinary-file", 0o600)
			case "unknown-unit":
				loadState = "not-found"
			case "unit-query-failed":
				serviceExit = "1"
			case "loaded-unit-unknown-active-state":
				activeExit = "4"
			case "malformed-auth-seed":
				secret = `{"CODEX_AUTH":"invalid-secret-marker","OPENAI_API_KEY":"fallback-does-not-authorize-cache-deletion"}`
			case "empty-auth-seed":
				secret = `{"CODEX_AUTH":"","NEW_KEY":"preserve-secret-marker"}`
			case "whitespace-auth-seed":
				secret = `{"CODEX_AUTH":" \t ","OPENAI_API_KEY":"preserve-secret-marker"}`
			case "multiline-whitespace-auth-seed":
				secret = `{"CODEX_AUTH":" \n\r\t ","OPENAI_API_KEY":"preserve-secret-marker"}`
			case "incomplete-auth-seed":
				secret = `{"CODEX_AUTH":{"auth_mode":"chatgpt","tokens":{"access_token":"incomplete-secret-marker"}}}`
			case "empty-auth-object":
				secret = `{"CODEX_AUTH":{}}`
			case "invalid-token-type":
				secret = `{"CODEX_AUTH":{"tokens":{"access_token":123,"refresh_token":"refresh"}}}`
			case "secret-path-mimics-codex-home-category":
				secretPath = "/test/CODEX_HOME"
				awsScript = "#!/bin/sh\nexit 1\n"
			}
			if scenario != "secret-path-mimics-codex-home-category" {
				awsScript = "#!/bin/sh\nprintf '%s' '" + secret + "'\n"
			}
			write(filepath.Join(bin, "aws"), awsScript, 0o700)
			write(filepath.Join(bin, "systemctl"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/service-calls\"\nif [ \"$2\" = show ]; then printf '"+loadState+"\\n'; exit "+serviceExit+"; fi\nif [ \"$2\" = is-active ]; then exit "+activeExit+"; fi\n", 0o700)
			before := reloadRuntimeSnapshot(t, home)
			script := buildSecretsReloadScript(secretPath, nil, "us-east-2", true)
			if scenario == "foreign-owner" {
				// Model another desktop UID without chown/root requirements.
				script = strings.Replace(script, "import os\n", "import os\nos.getuid = lambda: -1\n", 1)
			}
			if mountInfoPath != "" {
				script = strings.Replace(script, `pathlib.Path("/proc/self/mountinfo")`, `pathlib.Path("`+mountInfoPath+`")`, 1)
			}
			command := exec.Command("bash", "-c", script)
			command.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := command.CombinedOutput()
			if err == nil {
				t.Fatalf("unsafe preflight succeeded: %s", output)
			}
			expectedExit := map[string]int{
				"public-managed-directory":               21,
				"public-native-directory":                21,
				"public-explicit-directory":              21,
				"public-auth-file":                       21,
				"auth-file-symlink":                      21,
				"auth-file-hardlink":                     21,
				"auth-file-directory":                    21,
				"auth-home-file":                         21,
				"nfs-auth-directory":                     23,
				"nfs-bind-mounted-auth-file":             23,
				"unknown-auth-filesystem":                23,
				"foreign-owner":                          22,
				"unknown-unit":                           24,
				"unit-query-failed":                      24,
				"loaded-unit-unknown-active-state":       24,
				"malformed-auth-seed":                    20,
				"incomplete-auth-seed":                   20,
				"empty-auth-object":                      20,
				"invalid-token-type":                     20,
				"empty-auth-seed":                        20,
				"whitespace-auth-seed":                   20,
				"multiline-whitespace-auth-seed":         25,
				"secret-path-mimics-codex-home-category": 25,
			}[scenario]
			if expectedExit != 0 {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != expectedExit {
					t.Fatalf("exit code = %v, want %d", err, expectedExit)
				}
			}
			if strings.Contains(string(output), "secret-marker") {
				t.Fatal("credential appeared in diagnostics")
			}
			if scenario == "secret-path-mimics-codex-home-category" && strings.Contains(string(output), secretPath) {
				t.Fatal("untrusted secret path appeared in categorized diagnostics")
			}
			if after := reloadRuntimeSnapshot(t, home); !reflect.DeepEqual(before, after) {
				t.Fatal("preflight failure modified credential files, caches, permissions, or shell config")
			}
			calls, _ := os.ReadFile(filepath.Join(home, "service-calls"))
			if strings.HasSuffix(scenario, "whitespace-auth-seed") || scenario == "empty-auth-seed" {
				if len(calls) != 0 {
					t.Fatalf("blank seed validation must precede all service calls: %s", calls)
				}
			}
			for _, mutation := range []string{"stop bridgectl", "start bridgectl", "unset-environment", "daemon-reload"} {
				if strings.Contains(string(calls), mutation) {
					t.Fatalf("preflight failure mutated service: %s", calls)
				}
			}
		})
	}
}

func TestSecretsReloadUnexpectedOSErrorUsesUnknownCategory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "CODEX_HOME")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	script := buildSecretsReloadScript("/test/agents", nil, "us-east-2", true)
	script = strings.Replace(script, "try:\n    main()", "try:\n    raise OSError('/missing/CODEX_HOME')", 1)
	command := exec.Command("bash", "-c", script)
	command.Env = append(os.Environ(), "HOME="+home)
	output, err := command.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("exit = %v, want unknown category 1; output=%s", err, output)
	}
	if strings.Contains(string(output), "/missing/CODEX_HOME") {
		t.Fatalf("unexpected exception details leaked: %s", output)
	}
}
