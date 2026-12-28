package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orchael/desktopctl/internal/health"
	"github.com/orchael/desktopctl/internal/store"
)

// dailyComponents runs against only the desktop and workspace created by this
// runner. CLI and remote output are checked in memory, never written to state.
func dailyComponents(ctx context.Context, c *cli, host string) error {
	id, workspace := c.state.DesktopID, c.state.Name
	// Doctor's SSH checks establish the host key in the operator trust store
	// before agent tunnels use strict host-key checking.
	if err := checkDailyDoctor(ctx, c, 10*time.Second); err != nil {
		return err
	}
	for _, probe := range []struct {
		name string
		args []string
	}{
		{"version", []string{"version"}},
		{"operator prerequisites", []string{"check"}},
		{"fleet list", []string{"list", "--all", "--json"}},
		{"desktop status", []string{"status", id, "--json"}},
		{"browser URL", []string{"url", id, "--json"}},
		{"workspace list", []string{"workspace", "list", "--env", c.state.Environment, "--json"}},
		{"workspace status", []string{"workspace", "status", workspace, "--env", c.state.Environment, "--json"}},
		{"AMI list", []string{"ami", "list", "--json"}},
		{"park preview", []string{"park", id, "--dry-run"}},
		{"companion app URL", []string{"app", "url"}},
		{"agent status", []string{"agent", "status", id, "--tunnel", "ssh", "--json"}},
		{"agent providers", []string{"agent", "providers", id, "--tunnel", "ssh", "--json"}},
		{"agent sessions", []string{"agent", "sessions", id, "--tunnel", "ssh", "--json"}},
	} {
		logStage("daily " + probe.name)
		out, err := c.call(ctx, probe.args...)
		if err != nil {
			return fmt.Errorf("daily %s: %w", probe.name, err)
		}
		if len(out) == 0 {
			return fmt.Errorf("daily %s returned no result", probe.name)
		}
		if strings.Contains(strings.Join(probe.args, " "), "--json") && !json.Valid(out) {
			return fmt.Errorf("daily %s returned invalid JSON", probe.name)
		}
		if probe.name == "fleet list" && !strings.Contains(string(out), id) {
			return errors.New("daily fleet list omitted the test desktop")
		}
		switch probe.name {
		case "desktop status":
			var d store.Desktop
			if json.Unmarshal(out, &d) != nil || d.DesktopID != id || d.State != store.StateReady {
				return errors.New("daily desktop status did not report the ready fixture")
			}
		case "browser URL":
			var result map[string]string
			if json.Unmarshal(out, &result) != nil || !strings.HasPrefix(result["url"], "https://") {
				return errors.New("daily browser URL was missing or not HTTPS")
			}
		case "workspace list":
			if !strings.Contains(string(out), workspace) {
				return errors.New("daily workspace list omitted the test workspace")
			}
		case "workspace status":
			var w store.Workspace
			if json.Unmarshal(out, &w) != nil || w.WorkspaceName != workspace || w.AttachedDesktopID != id {
				return errors.New("daily workspace status did not show the attached fixture")
			}
		case "agent providers":
			if !strings.Contains(strings.ToLower(string(out)), "codex") || !strings.Contains(strings.ToLower(string(out)), "claude") {
				return errors.New("daily agent provider list omitted Codex or Claude")
			}
		}
	}
	if !c.state.NoDNS {
		logStage("daily DNS delegation")
		if _, err := c.call(ctx, "dns", "check"); err != nil {
			return fmt.Errorf("daily DNS delegation: %w", err)
		}
	}
	logStage("daily controller agent start and stop")
	echo, err := c.call(ctx, "agent", "start", id, "--provider", "echo", "--repo", "/workspace/"+strings.Split(c.state.Repo, "/")[1], "--tunnel", "ssh", "--json")
	if err != nil {
		return fmt.Errorf("daily agent start: %w", err)
	}
	var session struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(echo, &session) != nil || session.ID == "" {
		return errors.New("daily agent start returned no session ID")
	}
	active, err := c.call(ctx, "agent", "sessions", id, "--tunnel", "ssh", "--json")
	if err != nil {
		return fmt.Errorf("daily agent sessions after start: %w", err)
	}
	if !strings.Contains(string(active), session.ID) {
		return errors.New("daily agent session was not listed after start")
	}
	if _, err := c.call(ctx, "agent", "stop", id, session.ID, "--tunnel", "ssh"); err != nil {
		return fmt.Errorf("daily agent stop: %w", err)
	}
	script, err := scripts.ReadFile("remote_daily.py")
	if err != nil {
		return err
	}
	remotePath := "/home/ubuntu/.local/share/desktopctl-e2e/daily-smoke.py"
	if _, err := c.remote(ctx, host, "install -d -m 700 /home/ubuntu/.local/share/desktopctl-e2e && dd of="+shellQuote(remotePath)+" status=none && chmod 700 "+shellQuote(remotePath), script); err != nil {
		return err
	}
	logStage("daily remote tools, Bridge, Codex, Claude, and Pilot")
	workspacePath := "/workspace/" + strings.Split(c.state.Repo, "/")[1]
	out, err := c.remote(ctx, host, "XDG_RUNTIME_DIR=/run/user/$(id -u) python3 "+shellQuote(remotePath)+" "+shellQuote(workspacePath), nil)
	if err != nil {
		if label := dailyRemoteFailure(out); label != "" {
			return fmt.Errorf("daily remote %s failed; resources retained", label)
		}
		return fmt.Errorf("daily remote components: %w", err)
	}
	if strings.TrimSpace(string(out)) != "PASS daily-components" {
		return errors.New("daily remote components did not confirm success")
	}
	logStage("daily secrets reload")
	if _, err := c.call(ctx, "secrets", "reload", id); err != nil {
		return fmt.Errorf("daily secrets reload: %w", err)
	}
	if _, err := c.remote(ctx, host, "XDG_RUNTIME_DIR=/run/user/$(id -u) systemctl --user is-active --quiet bridgectl", nil); err != nil {
		return fmt.Errorf("bridge did not recover after secrets reload: %w", err)
	}
	return nil
}

func checkDailyDoctor(ctx context.Context, c *cli, interval time.Duration) error {
	logStage("daily desktop doctor")
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		out, err := c.call(waitCtx, "doctor", c.state.DesktopID, "--json")
		if err == nil {
			var report health.Report
			if json.Unmarshal(out, &report) != nil {
				return errors.New("daily desktop doctor returned invalid JSON")
			}
			if report.Passed && report.DesktopID == c.state.DesktopID && len(report.Checks) > 0 {
				return nil
			}
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("daily desktop doctor did not pass: %w", waitCtx.Err())
		case <-time.After(interval):
		}
	}
}

// Only labels emitted by remote_daily.py are safe to surface; provider output
// and arbitrary SSH stdout remain withheld.
func dailyRemoteFailure(out []byte) string {
	label := strings.TrimPrefix(strings.TrimSpace(string(out)), "FAIL ")
	for _, allowed := range []string{
		"cloud-init", "bridge-service", "desktop-service", "web-service", "docker-service",
		"bridge-version", "bridge-doctor", "bridge-server", "bridge-sessions",
		"codex-version", "claude-version", "opencode-version", "gemini-version",
		"pilot-registration", "git", "docker", "node", "go", "python", "uv",
		"tmux", "nvim", "helm", "bridge-providers", "pilot-tools",
		"codex-session", "claude-session", "workspace-argument",
	} {
		if label == allowed && strings.TrimSpace(string(out)) == "FAIL "+allowed {
			return allowed
		}
	}
	return ""
}

// dailyLifecycle exercises reversible stop/start and the explicit EFS
// park/unpark path on an isolated fixture, then verifies EFS contents survived.
func dailyLifecycle(ctx context.Context, c *cli, host string) error {
	id := c.state.DesktopID
	marker := "/workspace/.desktopctl-smoke-" + c.state.RunID
	if _, err := c.remote(ctx, host, "printf '%s' "+shellQuote(c.state.RunID)+" > "+shellQuote(marker), nil); err != nil {
		return fmt.Errorf("write isolated EFS marker: %w", err)
	}
	logStage("daily stop and start")
	if _, err := c.call(ctx, "stop", id); err != nil {
		return err
	}
	if err := waitDesktopState(ctx, c, store.StateStopped); err != nil {
		return err
	}
	if _, err := c.call(ctx, "start", id); err != nil {
		return err
	}
	if err := waitDesktopState(ctx, c, store.StateReady); err != nil {
		return err
	}
	if err := checkDailyMarker(ctx, c, marker); err != nil {
		return err
	}
	logStage("daily park and unpark")
	if _, err := c.call(ctx, "park", id, "--force"); err != nil {
		return err
	}
	if err := waitDesktopState(ctx, c, store.StateParked); err != nil {
		return err
	}
	if _, err := c.call(ctx, "unpark", id); err != nil {
		return err
	}
	if err := waitDesktopState(ctx, c, store.StateReady); err != nil {
		return err
	}
	if err := checkDailyMarker(ctx, c, marker); err != nil {
		return err
	}
	d, err := c.Desktop(ctx, id)
	if err != nil {
		return err
	}
	newHost := d.SSHTarget
	if newHost == "" {
		newHost = "ubuntu@" + d.Hostname
	}
	c.hostKeyAlias = d.InstanceID
	_, err = c.remote(ctx, newHost, "rm -- "+shellQuote(marker), nil)
	return err
}

func waitDesktopState(ctx context.Context, c *cli, want store.LifecycleState) error {
	for {
		d, err := c.Desktop(ctx, c.state.DesktopID)
		if err != nil {
			return err
		}
		if d.State == want {
			return nil
		}
		if d.State == store.StateFailed || d.State == store.StateTerminated {
			return fmt.Errorf("desktop entered %s while waiting for %s", d.State, want)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for desktop %s: %w", want, ctx.Err())
		case <-time.After(10 * time.Second):
		}
	}
}

func checkDailyMarker(ctx context.Context, c *cli, marker string) error {
	return checkDailyMarkerWithInterval(ctx, c, marker, 10*time.Second)
}

func checkDailyMarkerWithInterval(ctx context.Context, c *cli, marker string, interval time.Duration) error {
	d, err := c.Desktop(ctx, c.state.DesktopID)
	if err != nil {
		return err
	}
	c.hostKeyAlias = d.InstanceID
	host := d.SSHTarget
	if host == "" {
		host = "ubuntu@" + d.Hostname
	}
	if !strings.HasPrefix(host, "ubuntu@") || strings.ContainsAny(host, "\n\r \t") {
		return errors.New("invalid restored SSH target")
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		out, err := c.remote(waitCtx, host, "mountpoint -q /workspace && cat -- "+shellQuote(marker), nil)
		if err == nil {
			if strings.TrimSpace(string(out)) != c.state.RunID {
				return errors.New("EFS marker did not survive lifecycle transition")
			}
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("EFS marker was not readable after lifecycle transition: %w", waitCtx.Err())
		case <-time.After(interval):
		}
	}
}
