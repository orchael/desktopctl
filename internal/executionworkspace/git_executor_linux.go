package executionworkspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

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

// ExecuteStagedGit uses a broker-owned repository and pinned host keys.
func ExecuteStagedGit(ctx context.Context, client ExecutionSecrets, region, root string, request GitRequest) error {
	if request.Operation != "fetch" && request.Operation != "push" {
		return ErrGitUnavailable
	}
	stage, err := protectedGitStage(root, request)
	if err != nil {
		return err
	}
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
	if request.Operation == "fetch" {
		args = append(args, "fetch", "--no-tags", "--no-recurse-submodules", "--", remote, "refs/heads/"+request.Branch)
	} else {
		args = append(args, "push", "--no-verify", "--", remote, request.Revision+":refs/heads/"+request.Branch)
	}
	command := exec.CommandContext(ctx, "/usr/bin/git", args...) //nolint:gosec
	command.Dir = "/"
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=ssh", "GIT_SSH_COMMAND=" + ssh}
	if command.Run() != nil {
		return ErrGitUnavailable
	}
	return nil
}
