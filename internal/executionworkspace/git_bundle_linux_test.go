package executionworkspace

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedCheckoutAndCommitImport(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	run := filepath.Join(root, "run")
	stage := filepath.Join(root, "stage.git")
	out := filepath.Join(root, "checkout.git")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "/usr/bin/git", args...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git failed: %v: %s", err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q", run)
	git("-C", run, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", "fixture change")
	git("-C", run, "branch", "execution-transfer")
	revision := git("-C", run, "rev-parse", "HEAD")
	path := filepath.Join(root, "run.bundle")
	git("-C", run, "bundle", "create", path, executionBundleRef)
	git("init", "-q", "--bare", stage)
	bundle, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ImportStagedCommit(ctx, stage, strings.Repeat("0", 40), bytes.NewReader(bundle)); err != ErrFence {
		t.Fatal("unexpected digest accepted")
	}
	if err := ImportStagedCommit(ctx, stage, revision, bytes.NewReader(bundle)); err != nil {
		t.Fatal(err)
	}
	var checkout bytes.Buffer
	if err := ExportStagedCheckout(ctx, stage, revision, &checkout); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "--bare", out)
	if err := ImportStagedCommit(ctx, out, revision, &checkout); err != nil {
		t.Fatal(err)
	}
	checkoutPath := filepath.Join(root, "checkout")
	if err := os.Mkdir(checkoutPath, 0700); err != nil {
		t.Fatal(err)
	}
	git("--git-dir="+out, "--work-tree="+checkoutPath, "checkout", "--detach", revision)
	if got := git("--git-dir="+out, "rev-parse", "HEAD"); got != revision {
		t.Fatal("checkout revision changed")
	}
}
