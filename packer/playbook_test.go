package packer

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestRepositoryPinsGo126Everywhere(t *testing.T) {
	repoRoot := filepath.Clean("..")
	for _, name := range []string{
		"go.mod",
		"infra/pulumi/control-plane-access/go.mod",
		"infra/pulumi/desktop/go.mod",
		"infra/pulumi/foundation/go.mod",
	} {
		contents, err := os.ReadFile(filepath.Join(repoRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(contents), "\ngo 1.26.0\n") {
			t.Errorf("%s must require Go 1.26.0", name)
		}
	}

	for _, name := range []string{
		".github/workflows/ci.yml",
		".github/workflows/lint.yml",
		".github/workflows/publish-cli.yml",
	} {
		contents, err := os.ReadFile(filepath.Join(repoRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(contents), "go-version-file: go.mod") {
			t.Errorf("%s must derive the Go version from the root module", name)
		}
	}

	assertFileContains(t, filepath.Join(repoRoot, "Dockerfile.control-plane"), "FROM golang:1.26-bookworm AS api-build")
	assertFileContains(t, "variables.pkrvars.hcl", `go_version                    = "1.26.0"`)
	for _, want := range []string{
		`variable "go_version"`,
		`GoVersion                  = var.go_version`,
		`go_version=${var.go_version}`,
	} {
		assertFileContains(t, "ubuntu-desktop.pkr.hcl", want)
	}
	assertFileMatches(t, "ubuntu-desktop.pkr.hcl", `(?m)^\s+go_version\s+= var\.go_version$`)
	for _, want := range []string{
		"    - name: Remove any existing Go installation",
		"        path: /usr/local/go",
		"        state: absent",
		"    - name: Require the pinned Go version",
		`        that: go_ver_out.stdout == 'go version go' ~ go_version ~ ' linux/amd64'`,
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func assertFileContains(t *testing.T, name, want string) {
	t.Helper()
	contents, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if !strings.Contains(string(contents), want) {
		t.Errorf("%s must contain %q", name, want)
	}
}

func assertFileMatches(t *testing.T, name, pattern string) {
	t.Helper()
	contents, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if !regexp.MustCompile(pattern).Match(contents) {
		t.Fatalf("%s must match %q", name, pattern)
	}
}

func TestAMIPlaybookInstallsGoogleCloudCLI(t *testing.T) {
	for _, want := range []string{
		"    - name: Download Google Cloud apt signing key",
		"url: https://packages.cloud.google.com/apt/doc/apt-key.gpg",
		"dest: /etc/apt/keyrings/cloud.google.asc",
		"deb [signed-by=/etc/apt/keyrings/cloud.google.asc] https://packages.cloud.google.com/apt cloud-sdk main",
		"    - name: Install Google Cloud CLI",
		"        name: google-cloud-cli",
		"    - name: Verify Google Cloud CLI is installed",
		"ansible.builtin.command: gcloud version",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIPlaybookRetriesTransientAPTDownloads(t *testing.T) {
	assertFileContains(t, "playbook.yml", `/etc/apt/sources.list.d/ubuntu.sources`)
	assertFileContains(t, "playbook.yml", `https://archive.ubuntu.com/ubuntu`)
	assertFileContains(t, "playbook.yml", `/etc/apt/apt.conf.d/80-desktopctl-retries`)
	assertFileContains(t, "playbook.yml", `Acquire::Retries "3";`)
}

func TestAMIPlaybookMasksGenericBridgeUnit(t *testing.T) {
	for _, want := range []string{
		"    - name: Mask package bridge user service for ubuntu",
		"        path: /home/ubuntu/.config/systemd/user/bridge.service",
		"        src: /dev/null",
		"        state: link",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIPlaybookConfiguresBridgeSessionPersistence(t *testing.T) {
	assertFileContains(t, "playbook.yml", "          persistence:\n            db_path: /home/ubuntu/.config/bridgectl/sessions.db")
}

func TestAMIConfiguresVimAsDefaultEditor(t *testing.T) {
	for _, want := range []string{
		"- name: Configure Git editor for ubuntu",
		"community.general.git_config:",
		"        name: core.editor",
		"        value: vim",
		"- name: Add default editor to desktop sessions",
		"- name: Add visual editor to desktop sessions",
		"- name: Add Git editor to desktop sessions",
		`line: 'EDITOR=vim'`,
		`line: 'VISUAL=vim'`,
		`line: 'GIT_EDITOR=vim'`,
		"- name: Verify Git editor configuration in AMI",
		"community.general.git_config_info:",
		"- name: Require Vim as the Git editor in AMI",
		"- name: Verify default editor environment in AMI",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIPlaybookInstallsPinnedHelmArchive(t *testing.T) {
	playbook, err := os.ReadFile("playbook.yml")
	if err != nil {
		t.Fatalf("read AMI playbook: %v", err)
	}

	contents := string(playbook)
	requiredBlocks := []string{
		`    - name: Require helm_version
      ansible.builtin.assert:
        that: helm_version is defined and helm_version | length > 0`,
		`    - name: Require helm_sha256
      ansible.builtin.assert:
        that: helm_sha256 is defined and helm_sha256 is match('^[0-9a-f]{64}$')`,
		`    - name: Download pinned Helm release
      ansible.builtin.get_url:
        url: "https://get.helm.sh/helm-{{ helm_version }}-linux-amd64.tar.gz"
        dest: "/tmp/helm-{{ helm_version }}-linux-amd64.tar.gz"
        checksum: "sha256:{{ helm_sha256 }}"`,
		`    - name: Install pinned Helm binary
      ansible.builtin.copy:
        src: /tmp/desktopctl-helm/linux-amd64/helm
        dest: /usr/local/bin/helm`,
		`    - name: Verify Helm is installed
      ansible.builtin.command: /usr/local/bin/helm version --short
      register: helm_ver_out
      changed_when: false
      become: false`,
		`    - name: Require the pinned Helm version
      ansible.builtin.assert:
        that: (helm_ver_out.stdout | regex_replace('[+].*$', '')) == helm_version`,
	}
	for _, want := range requiredBlocks {
		if !strings.Contains(contents, want) {
			t.Errorf("AMI playbook does not contain required task:\n%s", want)
		}
	}
}

func TestAMIPlaybookInstallsTfenvWithHomebrew(t *testing.T) {
	for _, want := range []string{
		`    - name: Require terraform_version
      ansible.builtin.assert:
        that: terraform_version is defined and terraform_version | length > 0`,
		`    - name: Install tfenv via Homebrew
      ansible.builtin.command: /home/linuxbrew/.linuxbrew/bin/brew install tfenv
      args:
        creates: /home/linuxbrew/.linuxbrew/bin/tfenv
      become: false`,
		`    - name: Install pinned Terraform via tfenv
      ansible.builtin.command: /home/linuxbrew/.linuxbrew/bin/tfenv install {{ terraform_version }}
      args:
        creates: /home/ubuntu/.config/tfenv/versions/{{ terraform_version }}/terraform
      become: false`,
		`    - name: Select pinned Terraform via tfenv
      ansible.builtin.command: /home/linuxbrew/.linuxbrew/bin/tfenv use {{ terraform_version }}
      become: false`,
		`    - name: Verify tfenv is installed
      ansible.builtin.command: /home/linuxbrew/.linuxbrew/bin/tfenv --version
      changed_when: false
      become: false`,
		`    - name: Verify pinned Terraform is selected
      ansible.builtin.command: /home/linuxbrew/.linuxbrew/bin/terraform version
      register: terraform_ver_out
      changed_when: false
      become: false`,
		`        that: terraform_ver_out.stdout_lines[0] == 'Terraform v' ~ terraform_version`,
		`          terraform_version={{ terraform_version }}`,
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIConfigurationPinsTerraformVersion(t *testing.T) {
	assertFileContains(t, "variables.pkrvars.hcl", `terraform_version             = "1.16.5"`)
	for _, want := range []string{
		`variable "terraform_version"`,
		`TerraformVersion           = var.terraform_version`,
		`terraform_version=${var.terraform_version}`,
	} {
		assertFileContains(t, "ubuntu-desktop.pkr.hcl", want)
	}
	assertFileMatches(t, "ubuntu-desktop.pkr.hcl", `(?m)^\s+terraform_version\s+= var\.terraform_version$`)
}

func TestAMIConfigurationPinsHelmVersion(t *testing.T) {
	vars, err := os.ReadFile("variables.pkrvars.hcl")
	if err != nil {
		t.Fatalf("read Packer variables: %v", err)
	}
	template, err := os.ReadFile("ubuntu-desktop.pkr.hcl")
	if err != nil {
		t.Fatalf("read Packer template: %v", err)
	}

	if !strings.Contains(string(vars), `helm_version                  = "v4.3.1"`) {
		t.Fatal("Packer variables must pin Helm v4.3.1")
	}
	if !strings.Contains(string(vars), `helm_sha256                   = "0403a88ae20913d11b10a2467b50087721fea7581736da6b9d3992f5357fe54b"`) {
		t.Fatal("Packer variables must pin the verified Helm archive SHA-256")
	}
	for _, want := range []string{
		`variable "helm_version"`,
		`variable "helm_sha256"`,
		`HelmVersion                = var.helm_version`,
		`helm_version=${var.helm_version}`,
		`helm_sha256=${var.helm_sha256}`,
	} {
		if !strings.Contains(string(template), want) {
			t.Errorf("Packer template does not propagate Helm pin %q", want)
		}
	}
	assertFileMatches(t, "ubuntu-desktop.pkr.hcl", `(?m)^\s+helm_version\s+= var\.helm_version$`)
}

func TestAMIPlaybookInstallsPinnedVSCode(t *testing.T) {
	for _, want := range []string{
		`    - name: Require vscode_version`,
		`    - name: Require vscode_sha256`,
		`url: https://packages.microsoft.com/keys/microsoft.asc`,
		`URIs: https://packages.microsoft.com/repos/code`,
		`Signed-By: /etc/apt/keyrings/microsoft.asc`,
		`url: "https://packages.microsoft.com/repos/code/pool/main/c/code/code_{{ vscode_version }}_amd64.deb"`,
		`checksum: "sha256:{{ vscode_sha256 }}"`,
		`deb: /opt/desktopctl/vscode.deb`,
		`ansible.builtin.command: dpkg-query -W -f='${Version}' code`,
		`vscode_installed_version.stdout == vscode_version`,
		`path: /usr/share/applications/com.microsoft.VSCode.desktop`,
		`ansible.builtin.command: desktop-file-validate /usr/share/applications/com.microsoft.VSCode.desktop`,
		`ansible.builtin.command: /usr/bin/code --version`,
	} {
		assertFileContains(t, "playbook.yml", want)
	}
	assertFileContains(t, "variables.pkrvars.hcl", `vscode_version                = "1.139.1-1790309529"`)
	assertFileContains(t, "variables.pkrvars.hcl", `vscode_sha256                 = "cc8e35cf69ff4c7e515e19fa981bf6aba41f61ddb61c79370e9fe460c5dbaf8b"`)
	for _, want := range []string{
		`variable "vscode_version"`,
		`variable "vscode_sha256"`,
		`VSCodeVersion              = var.vscode_version`,
		`vscode_version=${var.vscode_version}`,
		`vscode_sha256=${var.vscode_sha256}`,
	} {
		assertFileContains(t, "ubuntu-desktop.pkr.hcl", want)
	}
}

func TestAMIPlaybookConfiguresDesktopLaunchers(t *testing.T) {
	for _, want := range []string{
		"URIs: https://dl.google.com/linux/chrome/deb/",
		"Signed-By: /etc/apt/keyrings/google-chrome.asc",
		"- google-chrome-stable",
		"- pcmanfm",
		"- x11-utils",
		"- wmctrl",
		"/home/ubuntu/Desktop/{{ item }}.desktop",
		"/usr/share/applications/io.elementary.terminal.desktop",
		"/usr/share/applications/google-chrome.desktop",
		"/home/ubuntu/.config/autostart/{{ item }}.desktop",
		"/usr/local/bin/desktopctl-first-session",
		"desktop-file-validate {{ item }}",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
	for name, wants := range map[string][]string{
		"Terminal.desktop":                 {"Type=Link", "URL=/usr/share/applications/io.elementary.terminal.desktop", "Icon=utilities-terminal"},
		"Chrome.desktop":                   {"Type=Link", "URL=/usr/share/applications/google-chrome.desktop", "Icon=google-chrome"},
		"desktopctl-icons.desktop":         {"Exec=pcmanfm --desktop --profile desktopctl", "OnlyShowIn=Pantheon;"},
		"desktopctl-first-session.desktop": {"Exec=/usr/local/bin/desktopctl-first-session", "OnlyShowIn=Pantheon;"},
	} {
		for _, want := range wants {
			assertFileContains(t, filepath.Join("files", name), want)
		}
	}
}

func TestFirstDesktopSessionOpensAppsOnce(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "launches")
	windowPath := filepath.Join(dir, "windows")
	for app, class := range map[string]string{"x-terminal-emulator": "terminal", "google-chrome-stable": "chrome"} {
		stub := "#!/bin/sh\nprintf '%s\\n' " + app + " >> \"$DESKTOPCTL_TEST_LAUNCHES\"\nprintf '0x1 0 " + class + "." + class + " host title\\n' >> \"$DESKTOPCTL_TEST_WINDOWS\"\n"
		if err := os.WriteFile(filepath.Join(bin, app), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "wmctrl"), []byte("#!/bin/sh\ncat \"$DESKTOPCTL_TEST_WINDOWS\" 2>/dev/null || true\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "xprop"), []byte("#!/bin/sh\necho '_NET_SUPPORTING_WM_CHECK(WINDOW): window id # 0x1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/sh\n/bin/sleep 0.05\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 2; run++ {
		cmd := exec.Command("sh", "files/desktopctl-first-session")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "XDG_STATE_HOME="+filepath.Join(dir, "state"), "DESKTOPCTL_TEST_LAUNCHES="+logPath, "DESKTOPCTL_TEST_WINDOWS="+windowPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run %d: %v: %s", run+1, err, out)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		data, err := os.ReadFile(logPath)
		if err == nil && strings.Count(string(data), "\n") == 2 {
			if !strings.Contains(string(data), "x-terminal-emulator\n") || !strings.Contains(string(data), "google-chrome-stable\n") {
				t.Fatalf("launched unexpected apps: %q", data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected each app to launch once, got %q (%v)", data, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFirstDesktopSessionRetriesOnlyFailedApp(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "launches")
	windowPath := filepath.Join(dir, "windows")
	for app, script := range map[string]string{
		"x-terminal-emulator":  "#!/bin/sh\nprintf 'terminal\\n' >> \"$DESKTOPCTL_TEST_LAUNCHES\"\nprintf '0x1 0 terminal.terminal host title\\n' >> \"$DESKTOPCTL_TEST_WINDOWS\"\n",
		"google-chrome-stable": "#!/bin/sh\nprintf 'chrome\\n' >> \"$DESKTOPCTL_TEST_LAUNCHES\"\nif [ \"${DESKTOPCTL_TEST_FAIL_CHROME:-}\" = 1 ]; then /bin/sleep 0.2; exit 9; fi\nprintf '0x2 0 chrome.chrome host title\\n' >> \"$DESKTOPCTL_TEST_WINDOWS\"\n",
		"xprop":                "#!/bin/sh\necho '_NET_SUPPORTING_WM_CHECK(WINDOW): window id # 0x1'\n",
		"wmctrl":               "#!/bin/sh\ncat \"$DESKTOPCTL_TEST_WINDOWS\" 2>/dev/null || true\n",
		"sleep":                "#!/bin/sh\n/bin/sleep 0.05\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, app), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stateHome := filepath.Join(dir, "state")
	for run := 0; run < 3; run++ {
		cmd := exec.Command("sh", "files/desktopctl-first-session")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "XDG_STATE_HOME="+stateHome, "DESKTOPCTL_TEST_LAUNCHES="+logPath, "DESKTOPCTL_TEST_WINDOWS="+windowPath)
		if run == 0 {
			cmd.Env = append(cmd.Env, "DESKTOPCTL_TEST_FAIL_CHROME=1")
		}
		out, err := cmd.CombinedOutput()
		if run == 0 && err == nil {
			t.Fatalf("failing Chrome launch was marked successful: %s", out)
		}
		if run > 0 && err != nil {
			t.Fatalf("run %d: %v: %s", run+1, err, out)
		}
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); strings.Count(got, "terminal\n") != 1 || strings.Count(got, "chrome\n") != 2 {
		t.Fatalf("want one terminal launch and two Chrome attempts, got %q", got)
	}
	for _, name := range []string{"terminal-started", "chrome-started"} {
		if _, err := os.Stat(filepath.Join(stateHome, "desktopctl", name)); err != nil {
			t.Fatalf("missing %s marker: %v", name, err)
		}
	}
}

func TestFirstDesktopSessionRetriesWhenWindowManagerBecomesReady(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for app, script := range map[string]string{
		"x-terminal-emulator":  "#!/bin/sh\nprintf 'terminal\\n' >> \"$DESKTOPCTL_TEST_LAUNCHES\"\nprintf '0x1 0 terminal.terminal host title\\n' >> \"$DESKTOPCTL_TEST_WINDOWS\"\n",
		"google-chrome-stable": "#!/bin/sh\nprintf 'chrome\\n' >> \"$DESKTOPCTL_TEST_LAUNCHES\"\nprintf '0x2 0 chrome.chrome host title\\n' >> \"$DESKTOPCTL_TEST_WINDOWS\"\n",
		"xprop":                "#!/bin/sh\nif [ -e \"$DESKTOPCTL_TEST_WM_READY\" ]; then echo '_NET_SUPPORTING_WM_CHECK(WINDOW): window id # 0x1'; else exit 1; fi\n",
		"wmctrl":               "#!/bin/sh\ncat \"$DESKTOPCTL_TEST_WINDOWS\" 2>/dev/null || true\n",
		"sleep":                "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, app), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stateHome := filepath.Join(dir, "state")
	logPath := filepath.Join(dir, "launches")
	windowPath := filepath.Join(dir, "windows")
	readyPath := filepath.Join(dir, "wm-ready")
	for run := 0; run < 2; run++ {
		cmd := exec.Command("sh", "files/desktopctl-first-session")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "XDG_STATE_HOME="+stateHome, "DESKTOPCTL_TEST_LAUNCHES="+logPath, "DESKTOPCTL_TEST_WINDOWS="+windowPath, "DESKTOPCTL_TEST_WM_READY="+readyPath)
		out, err := cmd.CombinedOutput()
		if run == 0 {
			if err == nil {
				t.Fatalf("startup succeeded without a window manager: %s", out)
			}
			if _, err := os.Stat(logPath); !os.IsNotExist(err) {
				t.Fatalf("applications launched before window manager was ready: %v", err)
			}
			if err := os.WriteFile(readyPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatalf("retry after window manager ready: %v: %s", err, out)
		}
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); strings.Count(got, "terminal\n") != 1 || strings.Count(got, "chrome\n") != 1 {
		t.Fatalf("want each app launched once after readiness, got %q", got)
	}
}

func TestAMIPlaybookCreatesPrivateCodexHome(t *testing.T) {
	playbook, err := os.ReadFile("playbook.yml")
	if err != nil {
		t.Fatalf("read AMI playbook: %v", err)
	}

	want := `    - name: Create private native Codex home for ubuntu
      ansible.builtin.file:
        path: /home/ubuntu/.codex
        state: directory
        owner: ubuntu
        group: ubuntu
        mode: "0700"`
	if !strings.Contains(string(playbook), want) {
		t.Fatalf("AMI playbook does not create the native Codex home privately:\n%s", want)
	}
}

func TestAMIPlaybookConfiguresCodexUpdateCheck(t *testing.T) {
	for _, want := range []string{
		"../internal/provision/codex_home_config.py",
		"/home/ubuntu/.config/bridgectl/codex-home/config.toml",
		"Configure bridgectl Codex home update setting",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIPlaybookIncludesPinnedDeveloperTerminalRole(t *testing.T) {
	assertFileContains(t, "playbook.yml", `    - name: Configure pinned developer terminal workflow
      ansible.builtin.include_role:
        name: developer_terminal`)

	for _, want := range []string{
		`developer_terminal_nvchad_starter_revision: "e3572e1f5e1c297212c3deeb17b7863139ce663e"`,
		`developer_terminal_tmux_plugin_manager_revision: "e261deb1b47614eed3400089ce7197dc68acc4eb"`,
		`developer_terminal_catppuccin_tmux_revision: "d2d25bd3393fe43f19eb4fff6cdd2bdf5578e622"`,
		`developer_terminal_gitmux_version: "v0.11.5"`,
		`developer_terminal_gitmux_linux_amd64_checksum: "sha256:d46a10f5fe07ab5b8a902ac29c937e4d3c8d7f33ea30fa335d682601697b5a71"`,
	} {
		assertFileContains(t, filepath.Join("roles", "developer_terminal", "defaults", "main.yml"), want)
	}

	for name, wants := range map[string][]string{
		"chadrc.lua.j2": {`theme = "catppuccin"`},
		"tmux.conf.j2": {
			"set-option -g prefix C-a", "bind | split-window -h", "bind - split-window -v",
			"set-option -g automatic-rename off", "# set -g mouse on",
			"set -g @continuum-restore 'on'", "@catppuccin_window_status_style \"rounded\"",
			"catppuccin_status_application", "catppuccin_status_session", "catppuccin_status_cpu",
			"command -v gitmux", `"$HOME/.config/gitmux/gitmux.conf" #{q:pane_current_path}`,
			"run -b '~/.tmux/plugins/tpm/tpm'",
		},
		"gitmux.conf.j2": {"layout: [branch, remote-branch, divergence, \" - \", flags]"},
	} {
		for _, want := range wants {
			assertFileContains(t, filepath.Join("roles", "developer_terminal", "templates", name), want)
		}
	}

	tasksPath := filepath.Join("roles", "developer_terminal", "tasks", "main.yml")
	for _, want := range []string{
		"Refuse to replace an unmanaged Neovim configuration",
		"Refuse to replace an unmanaged tmux configuration",
		"Install pinned tmux plugins",
		"Verify NvChad starts without interaction",
		"Verify tmux starts in detached mode",
		"developer_terminal_gitmux_version_output.stdout | trim\n    != (developer_terminal_gitmux_version | regex_replace('^v', ''))",
		"Mark Neovim configuration as managed before installation",
		"Mark tmux configuration as managed before installation",
		"not (developer_terminal_nvim_config.stat.islnk | default(false))\n        and (",
		"not (developer_terminal_tmux_config.stat.islnk | default(false))\n        and (",
	} {
		assertFileContains(t, tasksPath, want)
	}

	assertFileContains(t, "playbook.yml", `    - name: Configure GitHub CLI editor for ubuntu
      ansible.builtin.command: /usr/bin/gh config set editor vim`)
}

func TestAMIInstallsPinnedBallastAndUserSetup(t *testing.T) {
	assertFileContains(t, "variables.pkrvars.hcl", `ballast_version               = "v6.0.0"`)
	assertFileContains(t, "variables.pkrvars.hcl", `ballast_sha256                = "7934caa6c215a274bd46cdaeb3b5a5298cef6fac1c4fa4409f31139ba4fe7e39"`)
	for _, want := range []string{
		`variable "ballast_version"`,
		`variable "ballast_sha256"`,
		`BallastVersion             = var.ballast_version`,
		`ballast_version=${var.ballast_version} ballast_sha256=${var.ballast_sha256}`,
	} {
		assertFileContains(t, "ubuntu-desktop.pkr.hcl", want)
	}
	assertFileMatches(t, "ubuntu-desktop.pkr.hcl", `(?m)^\s+ballast_version\s+= var\.ballast_version$`)
	for _, want := range []string{
		"ballast_version is match('^v6\\.0\\.[0-9]+$')",
		`checksum: "sha256:{{ ballast_sha256 }}"`,
		"dest: /usr/local/bin/ballast",
		"ballast setup --target claude,codex",
		"ballast setup --status --target claude,codex",
		"CODEX_HOME: /home/ubuntu/.config/bridgectl/codex-home",
		"ballast setup --target codex",
		"ballast setup --status --target codex",
		"become_user: ubuntu",
		"claude: MCP configured",
		"codex: MCP configured",
		"ballast_ver_out.stdout == (ballast_version | regex_replace('^v', ''))",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIConfiguresSharedPilotMCP(t *testing.T) {
	for _, want := range []string{
		"src: ../internal/provision/pilot_display_detect.sh",
		"npm install --prefix /opt/desktopctl/pilot --no-save --package-lock=false --ignore-scripts @everydaydevopsio/pilot@0.7.1",
		"/opt/desktopctl/pilot/node_modules/.bin/pilot --version",
		"pilot_version_result.stdout == '0.7.1'",
		"src: ../internal/provision/pilot_mcp_setup.py",
		"dest: /usr/local/bin/desktopctl-pilot-mcp-setup",
		"Configure Pilot MCP for Claude and both Codex homes",
		"desktopctl-pilot-mcp-setup --home /home/ubuntu",
		"desktopctl-pilot-mcp-setup --home /home/ubuntu --status",
		"Require Pilot MCP and tool approvals",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestAMIInstallsMCAKubernetesMCP(t *testing.T) {
	for _, want := range []string{
		"npm install --prefix /opt/desktopctl/mca --no-save --package-lock=false kubernetes-mcp-server@0.0.67",
		"/opt/desktopctl/mca/node_modules/.bin/kubernetes-mcp-server --version",
		"mca_mcp_version_result.stdout is match('^v0[.]0[.]67$')",
	} {
		assertFileContains(t, "playbook.yml", want)
	}
	data, err := os.ReadFile("playbook.yml")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "mca_mcp_version_result.stdout is match('"
	_, expression, found := strings.Cut(string(data), prefix)
	if !found {
		t.Fatal("MCA MCP version assertion missing")
	}
	pattern, _, found := strings.Cut(expression, "')")
	if !found {
		t.Fatal("MCA MCP version assertion is malformed")
	}
	version := regexp.MustCompile(pattern)
	for _, value := range []string{"v0.0.67", "0.0.67", "v0.0.670", "v0.0.67-rc.1"} {
		if got, want := version.MatchString(value), value == "v0.0.67"; got != want {
			t.Errorf("version assertion matched %q = %v, want %v", value, got, want)
		}
	}
}

func TestAMIBallastSetupAssertionsAreYAMLStrings(t *testing.T) {
	data, err := os.ReadFile("playbook.yml")
	if err != nil {
		t.Fatal(err)
	}
	var plays []struct {
		Tasks []map[string]any `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(data, &plays); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, play := range plays {
		for _, task := range play.Tasks {
			name, _ := task["name"].(string)
			if name != "Require Ballast user SDLC guidance, skill, and MCP" && name != "Require Ballast in bridgectl Codex home" {
				continue
			}
			seen++
			assertion, ok := task["ansible.builtin.assert"].(map[string]any)
			if !ok {
				t.Fatalf("%s: missing assert task", name)
			}
			conditions, ok := assertion["that"].([]any)
			if !ok || len(conditions) == 0 {
				t.Fatalf("%s: missing assertion conditions", name)
			}
			for _, condition := range conditions {
				if _, ok := condition.(string); !ok {
					t.Fatalf("%s: condition parsed as %T, want string", name, condition)
				}
			}
		}
	}
	if seen != 2 {
		t.Fatalf("found %d Ballast setup assertions, want 2", seen)
	}
}

func TestAMIConfigurationPinsPlaywright(t *testing.T) {
	assertFileContains(t, "variables.pkrvars.hcl", `playwright_version            = "1.63.0"`)
	for _, want := range []string{
		`variable "playwright_version"`,
		`PlaywrightVersion          = var.playwright_version`,
		`playwright_version=${var.playwright_version}`,
	} {
		assertFileContains(t, "ubuntu-desktop.pkr.hcl", want)
	}
	assertFileMatches(t, "ubuntu-desktop.pkr.hcl", `(?m)^\s+playwright_version\s+= var\.playwright_version$`)
	assertFileContains(t, "playbook.yml", `playwright_version={{ playwright_version }}`)
}

func TestAMIPlaybookInstallsSharedPlaywrightChromium(t *testing.T) {
	for _, want := range []string{
		`- name: Require playwright_version`,
		`path: /opt/desktopctl/playwright-browsers`,
		`PLAYWRIGHT_BROWSERS_PATH: /opt/desktopctl/playwright-browsers`,
		`playwright@{{ playwright_version }}`,
		`install --with-deps chromium`,
		`DefaultEnvironment=PLAYWRIGHT_BROWSERS_PATH=/opt/desktopctl/playwright-browsers`,
		`path: /etc/environment`,
		`- name: Verify shared Playwright Chromium launches as ubuntu`,
		`PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD: "1"`,
		"- /usr/bin/env\n          - -u\n          - DISPLAY\n          - -u\n          - DBUS_SESSION_BUS_ADDRESS",
		`chromium.launch({headless: true, timeout: 90000})`,
		`until: playwright_launch_result.rc == 0`,
	} {
		assertFileContains(t, "playbook.yml", want)
	}
}

func TestDesktopSetupVerifiesDeveloperTerminalWorkflow(t *testing.T) {
	setup := filepath.Join("..", "ansible", "desktop-setup", "playbook.yml")
	for _, want := range []string{
		"Inspect AMI developer terminal workflow capability",
		"when: developer_terminal_ami_workflow.stat.exists",
		"Inspect managed Neovim workflow",
		"when: developer_terminal_nvim_workflow.stat.exists",
		"Inspect managed tmux workflow",
		"when: developer_terminal_tmux_workflow.stat.exists",
		"Verify NvChad starts without interaction",
		"Verify managed Neovim ownership",
		"Verify GitHub CLI editor configuration",
		"Verify managed tmux configuration and plugins",
		"Verify tmux starts in detached mode",
		"install_plugins",
		"status-right",
	} {
		assertFileContains(t, setup, want)
	}

	assertFileContains(t, "playbook.yml", "Write developer terminal workflow capability marker")
	for _, want := range []string{"install_plugins", "status-right"} {
		assertFileContains(t, filepath.Join("..", "tests", "integration", "fr05_toolchain_test.go"), want)
	}

	contents, err := os.ReadFile(setup)
	if err != nil {
		t.Fatalf("read desktop setup: %v", err)
	}
	tmuxStart := strings.Index(string(contents), "- name: Verify managed tmux configuration and plugins")
	tmuxEnd := strings.Index(string(contents), "- name: Verify tmux starts in detached mode")
	if tmuxStart < 0 || tmuxEnd <= tmuxStart {
		t.Fatal("desktop setup is missing the managed tmux verification block")
	}
	if strings.Contains(string(contents)[tmuxStart:tmuxEnd], ".config/nvim") {
		t.Fatal("tmux-marker-gated verification must not assert Neovim state")
	}
}
