package executionworkspace

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Bundle transfer keeps the privileged Git process away from the run user's
// repository and configuration. The caller supplies a broker-owned stage and
// a stream opened under the run identity.
const maxExecutionBundle = 64 << 20
const executionBundleRef = "refs/heads/execution-transfer"

func stagedGit(ctx context.Context, stage string, args ...string) ([]byte, error) {
	opts := []string{"--git-dir=" + stage, "-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	cmd := exec.CommandContext(ctx, "/usr/bin/git", append(opts, args...)...) //nolint:gosec
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file"}
	return cmd.Output()
}

// ExportStagedCheckout produces a credential-free Git bundle of the exact
// commit. The run-side checkout must consume it using the separate run UID.
func ExportStagedCheckout(ctx context.Context, stage, revision string, output io.Writer) error {
	if !revisionPattern.MatchString(revision) {
		return ErrFence
	}
	if result, err := stagedGit(ctx, stage, "cat-file", "-t", revision); err != nil || strings.TrimSpace(string(result)) != "commit" {
		return ErrGitUnavailable
	}
	scratch, err := os.MkdirTemp(stage, ".execution-export-")
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if _, err := stagedGit(ctx, stage, "update-ref", executionBundleRef, revision); err != nil {
		return ErrGitUnavailable
	}
	defer func() { _, _ = stagedGit(ctx, stage, "update-ref", "-d", executionBundleRef, revision) }()
	bundle := scratch + "/transfer.bundle"
	if _, err := stagedGit(ctx, stage, "bundle", "create", bundle, executionBundleRef); err != nil {
		return ErrGitUnavailable
	}
	file, err := os.Open(bundle)
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.Size() > maxExecutionBundle {
		return ErrGitUnavailable
	}
	if _, err := io.Copy(output, file); err != nil {
		return ErrGitUnavailable
	}
	return nil
}

// ImportStagedCommit accepts only a bounded bundle with one expected head.
// It never uses a path, Git configuration or ref supplied by the run user.
func ImportStagedCommit(ctx context.Context, stage, revision string, input io.Reader) error {
	return importStagedBundle(ctx, stage, revision, executionBundleRef, input)
}

func importStagedBundle(ctx context.Context, stage, revision, ref string, input io.Reader) error {
	if !revisionPattern.MatchString(revision) {
		return ErrFence
	}
	file, err := os.CreateTemp(stage, ".execution-import-")
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = os.Remove(file.Name()) }()
	n, copyErr := io.Copy(file, io.LimitReader(input, maxExecutionBundle+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n > maxExecutionBundle {
		return ErrGitUnavailable
	}
	heads, err := stagedGit(ctx, stage, "bundle", "list-heads", file.Name())
	if err != nil || strings.TrimSpace(string(heads)) != revision+" "+ref {
		return ErrFence
	}
	if _, err := stagedGit(ctx, stage, "-c", "fetch.fsckObjects=true", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--", file.Name(), ref); err != nil {
		return ErrGitUnavailable
	}
	kind, err := stagedGit(ctx, stage, "cat-file", "-t", revision)
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		return ErrGitUnavailable
	}
	return nil
}
