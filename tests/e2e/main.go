// E2E is opt-in: go test runs only offline safety tests; go run provisions AWS.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/orchael/desktopctl/internal/config"
	"github.com/orchael/desktopctl/internal/store"
)

//go:embed remote_codex.py remote_daily.py
var scripts embed.FS

type executor func(context.Context, string, []string, []byte) ([]byte, error)

var (
	runCommand executor = execute
	resolveAMI          = resolveSmokeAMI
)

// Do not include captured stderr/stdout in errors: providers may print auth.
func execute(ctx context.Context, program string, args []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("%s failed: %s (%w); raw output withheld to protect credentials", filepath.Base(program), failureCategory(stdout.String()+"\n"+stderr.String()), err)
	}
	return stdout.Bytes(), nil
}

func failureCategory(output string) string {
	output = strings.ToLower(output)
	for _, entry := range []struct {
		category string
		patterns []string
	}{
		{"cloud_init_render", []string{"render cloud-init", "compress cloud-init user-data"}},
		{"user_data_too_large", []string{"user data is limited", "user data size", "user data exceeds", "user-data exceeds"}},
		{"foundation_unavailable", []string{"read foundation stack outputs", "foundation stack incomplete"}},
		{"workspace_conflict", []string{"repo set does not match", "is already attached", "check desktop name availability", "is already in use by desktop", "missing efs attachment metadata"}},
		{"fleet_record_write", []string{"create fleet record", "update fleet record", "mark ready"}},
		{"repository_access", []string{"repository not found", "could not read from remote repository", "repository access", "authentication failed for 'https://github.com"}},
		{"secret_lookup", []string{"resourcenotfoundexception", "secrets manager", "getsecretvalue", "secret not found"}},
		{"invalid_options", []string{"unknown flag", "required flag", "invalid argument", "invalid value"}},
		{"configuration_missing", []string{"not configured", "is not set in config", "no active ami", "no default ami"}},
		{"access_denied", []string{"accessdenied", "permission denied", "unauthorizedoperation"}},
		{"network_unreachable", []string{"no such host", "network is unreachable", "connection timed out"}},
	} {
		for _, pattern := range entry.patterns {
			if strings.Contains(output, pattern) {
				return entry.category
			}
		}
	}
	return "command_failed"
}

type cli struct {
	binary       string
	state        *state
	exec         executor
	hostKeyAlias string
}

func (c *cli) call(ctx context.Context, args ...string) ([]byte, error) {
	args = append(args, "--config", c.state.Config)
	if c.state.Profile != "" {
		args = append(args, "--profile", c.state.Profile)
	}
	if c.state.Region != "" {
		args = append(args, "--region", c.state.Region)
	}
	return c.exec(ctx, c.binary, args, nil)
}

func (c *cli) Workspace(ctx context.Context, name string) (store.Workspace, error) {
	var w store.Workspace
	b, e := c.call(ctx, "workspace", "status", name, "--env", c.state.Environment, "--json")
	if e == nil {
		e = json.Unmarshal(b, &w)
	}
	return w, e
}

func (c *cli) Desktop(ctx context.Context, id string) (store.Desktop, error) {
	var d store.Desktop
	b, e := c.call(ctx, "status", id, "--json")
	if e == nil {
		e = json.Unmarshal(b, &d)
	}
	return d, e
}

func (c *cli) Terminate(ctx context.Context, id string) error {
	logStage("terminate " + id)
	_, e := c.call(ctx, "terminate", id, "--force")
	return e
}

func (c *cli) DeleteWorkspace(ctx context.Context, name string) error {
	logStage("delete workspace " + name)
	_, e := c.call(ctx, "workspace", "delete", name, "--env", c.state.Environment)
	return e
}

func logStage(stage string) {
	fmt.Fprintf(os.Stderr, "e2e %s: %s\n", time.Now().UTC().Format(time.RFC3339), stage)
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "E2E FAIL:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("e2e", flag.ContinueOnError)
	binary := flags.String("cli", "./bin/desktopctl", "locally built desktopctl binary")
	bridge := flags.String("bridgectl-binary", "", "locally built Linux amd64 bridgectl to install on the test desktop (required for a new run)")
	ami := flags.String("ami", "", "exact candidate AMI ID to test on a new run")
	configPath := flags.String("config", "", "desktopctl config (defaults to the XDG operator config)")
	profile := flags.String("profile", "", "AWS profile override")
	region := flags.String("region", "", "AWS region override")
	noDNS := flags.Bool("no-dns", false, "create desktop without Route53 DNS")
	repo := flags.String("repo", "", "GitHub owner/desktopctl (defaults to this checkout's origin)")
	key := flags.String("ssh-key", "", "SSH private key; must identify the same file as desktop.ssh_key_path in config")
	statePath := flags.String("state", "", "new state file; defaults to a unique directory under /tmp")
	reuse := flags.String("reuse", "", "reuse resources from this runner's state file")
	clean := flags.String("cleanup", "", "terminate/delete only resources owned by this runner state file")
	keep := flags.Bool("keep", false, "retain desktop and workspace after success (failures always retain)")
	scenario := flags.String("scenario", "codex-auth", "scenario to run (ssh-login, codex-auth, daily-components, or daily-lifecycle)")
	timeout := flags.Duration("timeout", 30*time.Minute, "maximum time for create/readiness/scenario; cleanup gets a separate 15 minutes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *reuse != "" && *clean != "" {
		return errors.New("--reuse and --cleanup are mutually exclusive")
	}
	if *scenario != "codex-auth" && *scenario != "ssh-login" && *scenario != "daily-components" && *scenario != "daily-lifecycle" {
		return fmt.Errorf("unknown scenario %q", *scenario)
	}
	if *scenario == "codex-auth" && *reuse == "" && *clean == "" && *bridge == "" {
		return errors.New("--bridgectl-binary is required so new runs test the auth fix")
	}
	if *ami != "" && !regexp.MustCompile(`^ami-[0-9a-f]{8,17}$`).MatchString(*ami) {
		return errors.New("--ami must be a valid AMI ID")
	}
	if (*scenario == "daily-components" || *scenario == "daily-lifecycle") && *bridge != "" {
		return errors.New("daily release smoke cannot replace the AMI's bridgectl binary")
	}
	var s *state
	var err error
	var checkoutVersion, checkoutReason string
	if *reuse != "" || *clean != "" {
		p := *reuse
		if *clean != "" {
			p = *clean
		}
		s, err = loadState(p)
		if err != nil {
			return err
		}
		if *configPath != "" || *profile != "" || *region != "" || *statePath != "" || *repo != "" || *noDNS || *ami != "" {
			return errors.New("reuse/cleanup use the persisted config/profile/region; do not override resource identity")
		}
		if *key != "" {
			s.SSHKey = *key
		}
		if *reuse != "" && s.Scenario != "" && s.Scenario != *scenario {
			return fmt.Errorf("runner state is for %s, not %s", s.Scenario, *scenario)
		}
		if *reuse != "" && s.ReleaseEligible {
			checkoutVersion, checkoutReason = smokeCheckoutVersion(ctx, runCommand)
			if checkoutVersion == "" || checkoutVersion != s.TestVersion {
				return fmt.Errorf("release smoke reuse requires the same clean checkout version %s (found %s)", s.TestVersion, checkoutReason)
			}
			checkoutRevision, tagged := smokeCheckoutRevision(ctx, runCommand, checkoutVersion)
			cliVersion, e := smokeCLIVersion(ctx, runCommand, *binary)
			cliRevision, modified, revisionErr := smokeCLIRevision(ctx, runCommand, *binary)
			if !tagged || checkoutRevision != s.TestRevision || e != nil || cliVersion != s.CLIVersion || cliVersion != checkoutVersion || revisionErr != nil || modified || cliRevision != s.CLIRevision || cliRevision != checkoutRevision {
				return fmt.Errorf("release smoke reuse requires CLI version %s", checkoutVersion)
			}
			if err := s.disableReleaseEligibility(); err != nil {
				return err
			}
		}
	} else {
		if *repo == "" {
			origin, e := runCommand(ctx, "git", []string{"remote", "get-url", "origin"}, nil)
			if e != nil {
				return fmt.Errorf("read this checkout's origin: %w", e)
			}
			*repo, e = githubRepo(string(origin))
			if e != nil {
				return e
			}
		}
		if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/desktopctl$`).MatchString(*repo) {
			return errors.New("--repo must identify a GitHub owner/desktopctl checkout")
		}
		if *configPath == "" {
			defaultPath, e := config.DefaultPath()
			if e != nil {
				return e
			}
			*configPath = defaultPath
		}
		*configPath, err = filepath.Abs(*configPath)
		if err != nil {
			return err
		}
		cfg, e := config.LoadOrDefault(*configPath)
		if e != nil {
			return e
		}
		if *region == "" {
			*region = cfg.AWS.Region
		}
		if *profile == "" {
			*profile = cfg.AWS.Profile
		}
		if *key == "" {
			*key = cfg.Desktop.SSHKeyPath
		}
		if *key == "" {
			return errors.New("SSH key is required via config or --ssh-key")
		}
		if _, e = os.Stat(*key); e != nil {
			return e
		}
		if err = validateScenarioSSHKey(&state{Config: *configPath, SSHKey: *key}); err != nil {
			return err
		}
		// Snapshot cleanliness before a repository-local --state can make Git dirty.
		checkoutVersion, checkoutReason = smokeCheckoutVersion(ctx, runCommand)
		cliVersion := ""
		checkoutRevision, cliRevision, tagged := "", "", false
		if checkoutVersion != "" && (*scenario == "daily-components" || *scenario == "daily-lifecycle") {
			cliVersion, err = smokeCLIVersion(ctx, runCommand, *binary)
			if err != nil || cliVersion != checkoutVersion {
				return fmt.Errorf("release smoke requires CLI version %s; rebuild --cli from this checkout", checkoutVersion)
			}
			checkoutRevision, tagged = smokeCheckoutRevision(ctx, runCommand, checkoutVersion)
			var modified bool
			cliRevision, modified, err = smokeCLIRevision(ctx, runCommand, *binary)
			if err != nil || modified || checkoutRevision == "" || cliRevision != checkoutRevision {
				return errors.New("release smoke requires a clean --cli binary built from this checkout revision")
			}
		}
		var id [8]byte
		if _, e = rand.Read(id[:]); e != nil {
			return e
		}
		runID := hex.EncodeToString(id[:])
		if *statePath == "" {
			dir, e := os.MkdirTemp("", "desktopctl-e2e-")
			if e != nil {
				return e
			}
			*statePath = filepath.Join(dir, "state.json")
		}
		// Exclusive reservation prevents accidentally replacing another run's manifest.
		f, e := os.OpenFile(*statePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if e != nil {
			return e
		}
		f.Close()
		s = &state{Version: 1, RunID: runID, Name: "e2e-desktopctl-" + runID, Environment: cfg.Environment(), Owner: strings.Split(*repo, "/")[0], Repo: *repo, StartedAt: time.Now().UTC().Format(time.RFC3339), Config: *configPath, Profile: *profile, Region: *region, SSHKey: *key, NoDNS: *noDNS, Scenario: *scenario, TestVersion: checkoutVersion, TestRevision: checkoutRevision, CLIVersion: cliVersion, CLIRevision: cliRevision, ReleaseEligible: checkoutVersion != "" && cliVersion == checkoutVersion && tagged && cliRevision == checkoutRevision && *bridge == "" && (*scenario == "daily-components" || *scenario == "daily-lifecycle"), Path: *statePath, Result: "creating"}
		if err = s.save(); err != nil {
			return err
		}
	}
	if *clean == "" {
		if err = validateScenarioSSHKey(s); err != nil {
			return err
		}
	}
	logStage("state " + s.Path + "; workspace " + s.Name)
	c := &cli{binary: *binary, state: s, exec: runCommand}
	defer func() {
		fmt.Fprintf(os.Stderr, "Resources: desktop=%s workspace=%s state=%s\n", s.DesktopID, s.Name, s.Path)
	}()
	if *clean != "" {
		cleanupCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		if !s.WorkspaceCreated && s.WorkspaceCreateAttempted {
			if err = recoverWorkspace(cleanupCtx, c, s); err != nil {
				return err
			}
		}
		return cleanup(cleanupCtx, c, s)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if *scenario == "daily-components" {
		logStage("daily operator prerequisites")
		if _, err := c.call(ctx, "check"); err != nil {
			return fmt.Errorf("daily operator prerequisites before provisioning: %w", err)
		}
	}
	if *reuse != "" {
		if (!s.WorkspaceCreated && !s.WorkspaceCreateAttempted) || s.DesktopTerminated || s.WorkspaceDeleted {
			return errors.New("state has no reusable desktop/workspace")
		}
		if !s.DesktopCreated && *scenario == "codex-auth" && *bridge == "" {
			return errors.New("--bridgectl-binary is required when resuming a workspace to create its desktop")
		}
		err = resume(ctx, c, s)
	} else {
		if *ami != "" {
			s.AMIID = *ami
			err = s.save()
			logStage("selected AMI " + *ami + " (explicit candidate)")
		} else {
			err = selectAndPinAMI(ctx, s, checkoutVersion, checkoutReason)
		}
		if err == nil {
			err = provision(ctx, c, s)
		}
	}
	if err == nil && s.AMIID == "" && (*scenario == "daily-components" || *scenario == "daily-lifecycle") {
		err = errors.New("daily smoke test cannot reuse a desktop without a pinned AMI in its runner state")
	}
	if err == nil {
		err = exercise(ctx, c, *bridge, *scenario)
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cleanupCancel()
	if e := finish(cleanupCtx, c, s, *keep, err); e != nil {
		return e
	}
	logStage("PASS " + *scenario)
	return nil
}

// Both create and secrets reload use the CLI config's SSH key. The runner must
// use that same file rather than silently test with an unrelated SSH identity.
func validateScenarioSSHKey(s *state) error {
	cfg, err := config.LoadOrDefault(s.Config)
	if err != nil {
		return err
	}
	configured, err := os.Stat(cfg.Desktop.SSHKeyPath)
	if err != nil {
		return fmt.Errorf("desktop.ssh_key_path must identify an existing private key for scenario creation and reload: %w", err)
	}
	selected, err := os.Stat(s.SSHKey)
	if err != nil {
		return err
	}
	if !configured.Mode().IsRegular() || !selected.Mode().IsRegular() || !os.SameFile(configured, selected) {
		return errors.New("--ssh-key must identify the same private key file as desktop.ssh_key_path; create and secrets reload use the configured key")
	}
	return nil
}

func githubRepo(origin string) (string, error) {
	origin = strings.TrimSpace(origin)
	for _, prefix := range []string{"git@github.com:", "https://github.com/", "ssh://git@github.com/"} {
		if strings.HasPrefix(origin, prefix) {
			repo := strings.TrimSuffix(strings.TrimPrefix(origin, prefix), ".git")
			if regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/desktopctl$`).MatchString(repo) {
				return repo, nil
			}
		}
	}
	return "", errors.New("origin must identify this GitHub desktopctl repository; specify --repo owner/desktopctl")
}

func provision(ctx context.Context, c *cli, s *state) error {
	s.WorkspaceCreateAttempted = true
	if err := s.save(); err != nil {
		return err
	}
	logStage("create EFS workspace " + s.Name)
	b, err := c.call(ctx, "workspace", "create", "--name", s.Name, "--env", s.Environment, "--github-owner", s.Owner, "--repo", s.Repo, "--json")
	var w store.Workspace
	if err == nil {
		err = json.Unmarshal(b, &w)
	}
	if err != nil {
		recoveryCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		recoveryErr := recoverWorkspace(recoveryCtx, c, s)
		return fmt.Errorf("workspace create failed; state retained for reuse/cleanup of exact workspace %s: %w", s.Name, errors.Join(err, recoveryErr))
	}
	if err = rememberWorkspace(s, w); err != nil {
		return err
	}
	return createDesktop(ctx, c, s)
}

func createdDuringRun(createdAt, startedAt string) bool {
	created, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return false
	}
	started, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return false
	}
	return !created.Before(started)
}

func rememberWorkspace(s *state, w store.Workspace) error {
	if !s.WorkspaceCreateAttempted || w.WorkspaceName != s.Name || w.WorkspaceID == "" || w.EFSAccessPointID == "" || w.WorkspaceMode != "efs" || w.Environment != s.Environment || w.GitHubOwner != s.Owner || !sameRepo(w.Repos, s.Repo) || !createdDuringRun(w.CreatedAt, s.StartedAt) || w.AttachedDesktopID != "" || w.State == store.WorkspaceStateDeleted {
		return errors.New("workspace recovery cannot prove this run created the exact unattached EFS workspace; ownership unchanged")
	}
	tentative := *s
	tentative.WorkspaceID = w.WorkspaceID
	tentative.AccessPointID = w.EFSAccessPointID
	tentative.WorkspaceCreated = true
	if err := tentative.save(); err != nil {
		return err
	}
	*s = tentative
	return nil
}

func recoverWorkspace(ctx context.Context, c *cli, s *state) error {
	if !s.WorkspaceCreateAttempted {
		return errors.New("workspace creation was not attempted by this runner")
	}
	w, err := c.Workspace(ctx, s.Name)
	if err != nil {
		return err
	}
	return rememberWorkspace(s, w)
}

// resume never creates a second workspace. It can recover a desktop whose CLI
// process exited before its ID reached the manifest, but only when its exact
// name, creation time, owner, repository, and owned workspace agree.
func resume(ctx context.Context, c *cli, s *state) error {
	if !s.WorkspaceCreated {
		if err := recoverWorkspace(ctx, c, s); err != nil {
			return err
		}
	}
	if !s.DesktopCreated {
		if err := recoverDesktop(ctx, c, s); err != nil {
			return err
		}
	}
	if err := validateResources(ctx, c, s); err != nil {
		return err
	}
	if !s.DesktopCreated {
		w, err := c.Workspace(ctx, s.Name)
		if err != nil {
			return err
		}
		if w.State != store.WorkspaceStateAvailable {
			return errors.New("runner workspace is not available; inspect its state before retrying desktop creation")
		}
		if s.AMIID == "" {
			version, reason := smokeCheckoutVersion(ctx, c.exec)
			if err := selectAndPinAMI(ctx, s, version, reason); err != nil {
				return err
			}
		}
		return createDesktop(ctx, c, s)
	}
	return nil
}

func selectAndPinAMI(ctx context.Context, s *state, version, reason string) error {
	selected, err := resolveAMI(ctx, s.Region, s.Profile, s.Config, version)
	if err != nil {
		return err
	}
	s.AMIID = selected
	if err := s.save(); err != nil {
		return err
	}
	logStage("selected AMI " + selected + " (" + reason + ")")
	return nil
}

// Both immediate failure recovery and later --reuse use this exact predicate.
func recoverDesktop(ctx context.Context, c *cli, s *state) error {
	all, err := c.call(ctx, "list", "--all", "--json")
	if err != nil {
		return err
	}
	var candidates []store.Desktop
	if err = json.Unmarshal(all, &candidates); err != nil {
		return err
	}
	var found *store.Desktop
	for _, candidate := range candidates {
		if candidate.DesktopName != s.Name || candidate.Environment != s.Environment {
			continue
		}
		if found != nil || candidate.DesktopID == "" || candidate.WorkspaceID != s.WorkspaceID || candidate.WorkspaceName != s.Name || candidate.GitHubOwner != s.Owner || !sameRepo(candidate.Repos, s.Repo) || (s.AMIID != "" && candidate.AMIID != s.AMIID) || !createdDuringRun(candidate.CreatedAt, s.StartedAt) || candidate.State == store.StateTerminated {
			return errors.New("desktop name collision does not identify one live desktop created for this runner workspace")
		}
		copy := candidate
		found = &copy
	}
	if found == nil {
		return nil
	}
	tentative := *s
	tentative.DesktopID = found.DesktopID
	tentative.DesktopCreated = true
	if err = validateResources(ctx, c, &tentative); err != nil {
		return err
	}
	if err = tentative.save(); err != nil {
		return err
	}
	*s = tentative
	return nil
}

func createDesktop(ctx context.Context, c *cli, s *state) error {
	if s.AMIID == "" {
		return errors.New("smoke desktop requires a resolved AMI before creation")
	}
	logStage("create desktop " + s.Name)
	args := []string{"create", "--env", s.Environment, "--name", s.Name, "--github-owner", s.Owner, "--workspace-mode", "efs", "--workspace-name", s.Name, "--repo", s.Repo, "--instance-type", "m7i.large", "--ami", s.AMIID, "--json"}
	if s.NoDNS {
		args = append(args, "--no-dns")
	}
	b, err := c.call(ctx, args...)
	var d store.Desktop
	if err == nil {
		// create emits a presentation map (some fields are strings whereas
		// status uses arrays/bools). Decode only the stable identifier here.
		var created struct {
			DesktopID string `json:"desktop_id"`
		}
		err = json.Unmarshal(b, &created)
		d.DesktopID = created.DesktopID
	}
	if err != nil {
		// Creation can fail after its fleet record was saved. Recover only the
		// unique name + exact workspace created in this run; never adopt by repo.
		discoveryCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return fmt.Errorf("desktop create failed; resources retained: %w", errors.Join(err, recoverDesktop(discoveryCtx, c, s)))
	}
	if d.DesktopID != "" {
		s.DesktopID = d.DesktopID
		s.DesktopCreated = true
		if e := s.save(); e != nil {
			return errors.Join(err, e)
		}
	}
	if s.DesktopID == "" {
		return errors.New("create returned no desktop ID; workspace retained")
	}
	return validateResources(ctx, c, s)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func (c *cli) remote(ctx context.Context, host, command string, input []byte) ([]byte, error) {
	args := []string{"-i", c.state.SSHKey, "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile=" + filepath.Join(filepath.Dir(c.state.Path), "known_hosts")}
	if c.hostKeyAlias != "" {
		args = append(args, "-o", "HostKeyAlias="+c.hostKeyAlias)
	}
	return c.exec(ctx, "ssh", append(args, host, command), input)
}

func exercise(ctx context.Context, c *cli, bridge, scenario string) error {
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
		return errors.New("invalid SSH target in desktop record")
	}
	logStage("wait for cloud-init, workspace clone, and bridge")
	for {
		_, err = c.remote(ctx, host, "test -f /var/lib/cloud/instance/boot-finished && test -d /workspace/"+strings.Split(c.state.Repo, "/")[1]+"/.git && XDG_RUNTIME_DIR=/run/user/$(id -u) systemctl --user is-active --quiet bridgectl", nil)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("readiness timeout: %w", ctx.Err())
		case <-time.After(10 * time.Second):
		}
	}
	if bridge != "" {
		logStage("install branch bridgectl binary")
		data, e := os.ReadFile(bridge)
		if e != nil {
			return e
		}
		if len(data) < 5 || string(data[:4]) != "\x7fELF" {
			return errors.New("bridgectl binary must be a Linux ELF executable")
		}
		_, err = c.remote(ctx, host, "set -e; install -d -m 700 /home/ubuntu/.local/share/desktopctl-e2e; dd of=/home/ubuntu/.local/share/desktopctl-e2e/bridgectl status=none; chmod 700 /home/ubuntu/.local/share/desktopctl-e2e/bridgectl; sudo install -m 755 /home/ubuntu/.local/share/desktopctl-e2e/bridgectl /usr/local/bin/bridgectl; XDG_RUNTIME_DIR=/run/user/$(id -u) systemctl --user restart bridgectl", data)
		if err != nil {
			return err
		}
	}
	if scenario == "codex-auth" {
		return codexScenario(ctx, c, host)
	}
	if scenario == "daily-components" {
		return dailyComponents(ctx, c, host)
	}
	if scenario == "daily-lifecycle" {
		return dailyLifecycle(ctx, c, host)
	}
	if scenario == "ssh-login" {
		logStage("verify SSH login and desktop identity")
		out, err := c.remote(ctx, host, "test \"$(id -un)\" = ubuntu && test -f /var/lib/cloud/instance/boot-finished && printf 'PASS ssh-login'", nil)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) != "PASS ssh-login" {
			return errors.New("SSH login did not confirm desktop readiness")
		}
		return nil
	}
	return fmt.Errorf("unimplemented scenario %s", scenario)
}

func codexScenario(ctx context.Context, c *cli, host string) (result error) {
	script, err := scripts.ReadFile("remote_codex.py")
	if err != nil {
		return err
	}
	remotePath := "/home/ubuntu/.local/share/desktopctl-e2e/codex-test.py"
	_, err = c.remote(ctx, host, "install -d -m 700 /home/ubuntu/.local/share/desktopctl-e2e && dd of="+shellQuote(remotePath)+" status=none", script)
	if err != nil {
		return err
	}
	action := func(action string) error {
		logStage("codex-auth " + action)
		workspace := "/workspace/" + strings.Split(c.state.Repo, "/")[1]
		b, e := c.remote(ctx, host, "XDG_RUNTIME_DIR=/run/user/$(id -u) E2E_WORKSPACE_PATH="+shellQuote(workspace)+" python3 "+shellQuote(remotePath)+" "+shellQuote(action), nil)
		if e != nil {
			category := strings.TrimSpace(string(b))
			for _, safe := range []string{"refresh_token_reused", "token_expired", "authentication_failed", "provider_unavailable", "response_timeout", "assertion_failed", "configuration_failed"} {
				if category == "FAIL "+safe {
					return fmt.Errorf("codex-auth %s: %s; resources retained", action, safe)
				}
			}
			return fmt.Errorf("codex-auth %s: %w; inspect desktop locally (no auth output collected)", action, e)
		}
		if strings.TrimSpace(string(b)) != "PASS "+action {
			return fmt.Errorf("codex-auth %s did not confirm success", action)
		}
		return nil
	}
	defer func() {
		restoreCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, e := c.remote(restoreCtx, host, "XDG_RUNTIME_DIR=/run/user/$(id -u) python3 "+shellQuote(remotePath)+" restore", nil)
		if e != nil {
			result = errors.Join(result, fmt.Errorf("restore provider config: %w", e))
		}
	}()
	if err = action("prepare"); err != nil {
		return err
	}
	if err = action("first"); err != nil {
		return err
	}
	if err = action("second"); err != nil {
		return err
	}
	logStage("explicit secrets reload while old provider sessions remain alive")
	if _, err = c.call(ctx, "secrets", "reload", c.state.DesktopID); err != nil {
		return err
	}
	if err = action("reloaded"); err != nil {
		return err
	}
	return action("third")
}
