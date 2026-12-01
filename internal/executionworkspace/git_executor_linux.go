package executionworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/sys/unix"
)

type ExecutionSecrets interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

var protectedGitPath = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

var gitAWSRegion = regexp.MustCompile("^[a-z]{2}-[a-z]+-[0-9]+$")

// defaultGitIdentity reads only the standard owner-scoped Dev secret. The
// caller is the privileged broker, never the run user or the SSM client.
func defaultGitIdentity(ctx context.Context, client ExecutionSecrets, region, repository string) ([]byte, error) {
	if !gitAWSRegion.MatchString(region) || !repoPattern.MatchString(repository) {
		return nil, ErrGitUnavailable
	}
	owner, _, _ := strings.Cut(repository, "/")
	id := "/desktopctl/dev/" + region + "/" + strings.ToLower(owner) + "/github"
	response, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(id), VersionStage: aws.String("AWSCURRENT"),
	})
	if err != nil || response == nil || response.SecretString == nil || len(*response.SecretString) > 65536 {
		return nil, ErrGitUnavailable
	}
	var secret struct {
		SSH string `json:"ssh_private_key"`
	}
	if json.Unmarshal([]byte(*response.SecretString), &secret) != nil ||
		!strings.HasPrefix(secret.SSH, "-----BEGIN OPENSSH PRIVATE KEY-----") {
		return nil, ErrGitUnavailable
	}
	return []byte(strings.TrimSpace(secret.SSH) + "\n"), nil
}

func protectedGitStage(root string, request GitRequest) (string, error) {
	if !request.valid() || os.Geteuid() != 0 || !protectedGitPath.MatchString(root) || filepath.Clean(root) != root || root == "/" {
		return "", ErrGitUnavailable
	}
	stage := filepath.Join(root, request.LeaseID, fmt.Sprint(request.Generation), "objects.git")
	hosts := filepath.Join(root, "github_known_hosts")
	// Every ancestor under root must be protected. Root configuration itself
	// is supplied by the privileged image, never by the incoming request.
	for _, path := range []string{root, filepath.Dir(filepath.Dir(stage)), filepath.Dir(stage), stage, hosts} {
		var stat unix.Stat_t
		if unix.Lstat(path, &stat) != nil || stat.Uid != 0 || stat.Mode&0022 != 0 || stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			return "", ErrGitUnavailable
		}
	}
	return stage, nil
}

// ExecuteStagedGit fetches into a temporary broker-owned repository and
// verifies the exact requested branch head before acknowledging the request.
func ExecuteStagedGit(ctx context.Context, client ExecutionSecrets, region, root string, request GitRequest) error {
	if request.Operation != "fetch" {
		return ErrGitUnavailable
	}
	return withTemporaryGitStage(ctx, root, request, func(stage string) error {
		if err := runStagedRemoteGit(ctx, client, region, root, stage, request); err != nil {
			return err
		}
		head, err := stagedGit(ctx, stage, "rev-parse", "--verify", "FETCH_HEAD")
		if err != nil || strings.TrimSpace(string(head)) != request.Revision {
			return ErrGitUnavailable
		}
		return nil
	})
}

func runStagedRemoteGit(ctx context.Context, client ExecutionSecrets, region, root, stage string, request GitRequest) error {
	hosts := filepath.Join(root, "github_known_hosts")
	key, err := defaultGitIdentity(ctx, client, region, request.Repository)
	if err != nil {
		return ErrGitUnavailable
	}
	defer clear(key)
	fd, err := unix.MemfdCreate("execution-git-key", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return ErrGitUnavailable
	}
	file := os.NewFile(uintptr(fd), "execution-git-key")
	defer func() { _ = file.Close() }()
	if file.Chmod(0400) != nil {
		return ErrGitUnavailable
	}
	if _, err := file.Write(key); err != nil {
		return ErrGitUnavailable
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL); err != nil {
		return ErrGitUnavailable
	}
	clear(key)
	ssh := fmt.Sprintf("/usr/bin/ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o IdentityAgent=none -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=%s -i /proc/%d/fd/%d", hosts, os.Getpid(), fd)
	remote := "ssh://git@github.com/" + request.Repository + ".git"
	args := []string{"--git-dir=" + stage, "-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	switch request.Operation {
	case "checkout":
		args = append(args, "fetch", "--no-tags", "--no-recurse-submodules", "--", remote, request.Revision)
	case "fetch":
		args = append(args, "fetch", "--no-tags", "--no-recurse-submodules", "--", remote, "refs/heads/"+request.Branch)
	case "push", "push_verified":
		if head, err := stagedGit(ctx, stage, "rev-parse", "--verify", request.Revision+"^{commit}"); err != nil || strings.TrimSpace(string(head)) != request.Revision {
			return ErrGitUnavailable
		}
		args = append(args, "push", "--no-verify", "--", remote, request.Revision+":refs/heads/"+request.Branch)
	default:
		return ErrGitUnavailable
	}
	run := func(capture bool, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, "/usr/bin/git", args...) //nolint:gosec
		command.Dir = "/"
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=ssh", "GIT_SSH_COMMAND=" + ssh}
		return runBoundGitProcess(command, capture)
	}
	if _, err := run(false, args...); err != nil {
		return ErrGitUnavailable
	}
	if request.Operation == "push_verified" {
		ref := "refs/heads/" + request.Branch
		output, err := run(true, "ls-remote", "--exit-code", "--refs", "--", remote, ref)
		if err != nil || !matchesRemoteHead(output, request.Revision, ref) {
			return ErrGitUnavailable
		}
	}
	return nil
}

// runBoundGitProcess owns the entire process group, including Git's SSH
// subprocess. WaitDelay also bounds inherited output pipes if a child survives
// after the direct process exits.
func runBoundGitProcess(command *exec.Cmd, capture bool) ([]byte, error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.WaitDelay = 2 * time.Second
	var output []byte
	var err error
	if capture {
		output, err = command.Output()
	} else {
		err = command.Run()
	}
	if command.Process != nil {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
	return output, err
}

func matchesRemoteHead(output []byte, revision, ref string) bool {
	return string(output) == revision+"\t"+ref+"\n"
}

// withTemporaryGitStage keeps private objects and privileged Git config out of
// the workspace; the stage is removed before the operation is acknowledged.
func withTemporaryGitStage(ctx context.Context, root string, request GitRequest, run func(string) error) (result error) {
	hosts := filepath.Join(root, "github_known_hosts")
	for path, kind := range map[string]uint32{root: unix.S_IFDIR, hosts: unix.S_IFREG} {
		var stat unix.Stat_t
		if unix.Lstat(path, &stat) != nil || stat.Uid != 0 || stat.Mode&0022 != 0 || stat.Mode&unix.S_IFMT != kind {
			return ErrGitUnavailable
		}
	}
	stage, err := os.MkdirTemp(root, gitStagePrefix(request.LeaseID, request.Generation))
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() {
		if os.RemoveAll(stage) != nil {
			result = ErrGitUnavailable
		}
	}()
	if _, err := stagedGit(ctx, stage, "init", "--bare", "--template="); err != nil {
		return ErrGitUnavailable
	}
	return run(stage)
}

func fetchStagedCheckout(ctx context.Context, client ExecutionSecrets, region, root string, request GitRequest, output io.Writer) error {
	return withTemporaryGitStage(ctx, root, request, func(stage string) error {
		if err := runStagedRemoteGit(ctx, client, region, root, stage, request); err != nil {
			return err
		}
		head, err := stagedGit(ctx, stage, "rev-parse", "--verify", "FETCH_HEAD")
		if err != nil || strings.TrimSpace(string(head)) != request.Revision {
			return ErrGitUnavailable
		}
		return ExportStagedCheckout(ctx, stage, request.Revision, output)
	})
}

const HostGitStageRoot = "/var/lib/desktopctl/execution-git/staging"

func gitStagePrefix(lease string, generation int32) string {
	return fmt.Sprintf(".operation-%s-%d-", lease, generation)
}

// CleanupProtectedGitStages removes only staging residue for the exact
// generation, after the trusted cleanup job has fenced outstanding operations.
func CleanupProtectedGitStages(root string, request Request) error {
	if !leasePattern.MatchString(request.LeaseID) || request.Generation < 1 {
		return ErrFence
	}
	var stat unix.Stat_t
	if err := unix.Lstat(root, &stat); err == unix.ENOENT {
		return nil
	} else if err != nil || stat.Uid != 0 || stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0777 != 0700 {
		return ErrGitUnavailable
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ErrGitUnavailable
	}
	prefix := gitStagePrefix(request.LeaseID, request.Generation)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) && (!entry.IsDir() || os.RemoveAll(filepath.Join(root, entry.Name())) != nil) {
			return ErrGitUnavailable
		}
	}
	return syncGitDirectory(root)
}
