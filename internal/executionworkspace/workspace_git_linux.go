package executionworkspace

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const HostWorkspaceRoot = "/var/lib/desktopctl/execution"

type runGitIdentity struct {
	uid, gid uint32
}

func executionGitIdentity() (runGitIdentity, error) {
	account, err := user.Lookup("desktop-execution")
	if err != nil || os.Geteuid() != 0 {
		return runGitIdentity{}, ErrGitUnavailable
	}
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 31)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 31)
	if uidErr != nil || gidErr != nil || uid == 0 || gid == 0 {
		return runGitIdentity{}, ErrGitUnavailable
	}
	return runGitIdentity{uint32(uid), uint32(gid)}, nil
}

func (identity runGitIdentity) command(ctx context.Context, path string, args ...string) *exec.Cmd {
	opts := []string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-c", "submodule.recurse=false"}
	command := exec.CommandContext(ctx, "/usr/bin/git", append(opts, args...)...) //nolint:gosec
	command.Dir = path
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "XDG_CONFIG_HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file"}
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: identity.uid, Gid: identity.gid}}
	return command
}

func workspaceGitPath(root string, request Request) string {
	return filepath.Join(root, "checkout-"+strconv.FormatInt(int64(request.Generation), 10)+"-"+request.LeaseID)
}

func prepareProtectedCheckout(ctx context.Context, request GitRequest, bundle io.Reader) error {
	identity, err := executionGitIdentity()
	if err != nil {
		return err
	}
	input := Request{LeaseID: request.LeaseID, Generation: request.Generation, Repository: request.Repository, BaseRevision: request.Revision}
	_, err = Apply(ctx, HostWorkspaceRoot, "prepare", input, func(ctx context.Context, path, _, revision string) error {
		return materializeExecutionBundle(ctx, identity, path, revision, bundle)
	})
	return err
}

func materializeExecutionBundle(ctx context.Context, identity runGitIdentity, path, revision string, bundle io.Reader) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return ErrGitUnavailable
	}
	if err := os.Chown(path, int(identity.uid), int(identity.gid)); err != nil {
		return ErrGitUnavailable
	}
	transfer, err := os.CreateTemp(filepath.Dir(path), ".checkout-input-")
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = os.Remove(transfer.Name()) }()
	n, copyErr := io.Copy(transfer, io.LimitReader(bundle, maxExecutionBundle+1))
	permissionErr := transfer.Chmod(0400)
	ownerErr := transfer.Chown(int(identity.uid), int(identity.gid))
	if errors.Join(copyErr, permissionErr, ownerErr, transfer.Close()) != nil || n == 0 || n > maxExecutionBundle {
		return ErrGitUnavailable
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--template="},
		{"-c", "fetch.fsckObjects=true", "fetch", "--no-tags", "--no-recurse-submodules", "--", transfer.Name(), executionBundleRef},
		{"checkout", "--quiet", "--detach", revision},
	} {
		if identity.command(ctx, path, args...).Run() != nil {
			return ErrGitUnavailable
		}
	}
	head, err := identity.command(ctx, path, "rev-parse", "--verify", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(head)) != revision {
		return ErrGitUnavailable
	}
	return nil
}

func pushProtectedCheckout(ctx context.Context, client ExecutionSecrets, region, stageRoot string, request GitRequest) error {
	identity, err := executionGitIdentity()
	if err != nil {
		return err
	}
	status, err := Apply(ctx, HostWorkspaceRoot, "status", Request{LeaseID: request.LeaseID, Generation: request.Generation}, nil)
	if err != nil || status.State != "ready" || status.WorkspaceRef != request.WorkspaceRef || status.Repository != request.Repository || !revisionPattern.MatchString(status.BaseRevision) {
		return ErrFence
	}
	return withTemporaryGitStage(ctx, stageRoot, request, func(stage string) error {
		if err := stageExecutionPush(ctx, identity, workspaceGitPath(HostWorkspaceRoot, status.Request), stage, status.BaseRevision, request.Revision); err != nil {
			return err
		}
		return runStagedRemoteGit(ctx, client, region, stageRoot, stage, request)
	})
}

func stageExecutionPush(ctx context.Context, identity runGitIdentity, checkout, stage, base, revision string) error {
	bundle, err := os.CreateTemp(stage, ".push-bundle-")
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = bundle.Close(); _ = os.Remove(bundle.Name()) }()
	command := identity.command(ctx, checkout, "bundle", "create", "-", "HEAD")
	command.Stdout = &checkoutWriter{target: bundle, remaining: maxExecutionBundle}
	if command.Run() != nil {
		return ErrGitUnavailable
	}
	if _, err := bundle.Seek(0, io.SeekStart); err != nil {
		return ErrGitUnavailable
	}
	if err := importStagedBundle(ctx, stage, revision, "HEAD", bundle); err != nil {
		return err
	}
	if _, err := stagedGit(ctx, stage, "merge-base", "--is-ancestor", base, revision); err != nil {
		return ErrFence
	}
	return nil
}
