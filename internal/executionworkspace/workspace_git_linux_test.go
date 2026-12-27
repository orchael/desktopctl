package executionworkspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedCheckoutAndPushStagingAcrossUIDs(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("run in a disposable root container to exercise the run UID")
	}
	ctx := context.Background()
	root, err := os.MkdirTemp("", "execution-run-uid-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	identity := runGitIdentity{65534, 65534}
	run, source, stage, remote := filepath.Join(root, "run"), filepath.Join(root, "source"), filepath.Join(root, "stage"), filepath.Join(root, "remote")
	git := func(args ...string) string {
		t.Helper()
		output, err := exec.CommandContext(ctx, "/usr/bin/git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git failed: %v: %s", err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q", source)
	git("-C", source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", "base")
	base := git("-C", source, "rev-parse", "HEAD")
	var bundle bytes.Buffer
	if err := ExportStagedCheckout(ctx, filepath.Join(source, ".git"), base, &bundle); err != nil {
		t.Fatal(err)
	}
	if err := materializeExecutionBundle(ctx, identity, run, base, &bundle); err != nil {
		t.Fatal(err)
	}
	if output, err := identity.command(ctx, run, "remote").Output(); err != nil || len(output) != 0 {
		t.Fatal("checkout unexpectedly has a remote")
	}
	if err := identity.command(ctx, run, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", "implementation").Run(); err != nil {
		t.Fatal(err)
	}
	head, err := identity.command(ctx, run, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.TrimSpace(string(head))
	git("init", "-q", "--bare", stage)
	git("init", "-q", "--bare", remote)
	if err := stageExecutionPush(ctx, identity, run, stage, base, base); !errors.Is(err, ErrFence) {
		t.Fatalf("substituted head accepted: %v", err)
	}
	if err := stageExecutionPush(ctx, identity, run, stage, strings.Repeat("0", 40), revision); !errors.Is(err, ErrFence) {
		t.Fatalf("wrong base accepted: %v", err)
	}
	if err := stageExecutionPush(ctx, identity, run, stage, base, revision); err != nil {
		t.Fatal(err)
	}
	if _, err := stagedGit(ctx, stage, "push", "--no-verify", "--", remote, revision+":refs/heads/crew/fixture"); err != nil {
		t.Fatal(err)
	}
	if got := git("--git-dir="+remote, "rev-parse", "refs/heads/crew/fixture"); got != revision {
		t.Fatal("wrong revision pushed")
	}
}

func TestCleanupProtectedGitStagesPreservesOtherGenerations(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("run in a disposable root container to exercise root-owned staging")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	input := Request{LeaseID: "01234567-0000-0000-0000-000000000000", Generation: 2}
	matching := gitStagePrefix(input.LeaseID, 2) + "lost"
	newer := gitStagePrefix(input.LeaseID, 3) + "active"
	for _, entry := range []string{matching, newer} {
		if err := os.Mkdir(filepath.Join(root, entry), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanupProtectedGitStages(root, input); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, matching)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale stage was preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, newer)); err != nil {
		t.Fatalf("newer stage was affected: %v", err)
	}
}
