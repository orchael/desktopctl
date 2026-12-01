package executionworkspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type gitSecretFixture func(*secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error)

func (s gitSecretFixture) GetSecretValue(_ context.Context, input *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return s(input)
}

func TestDefaultExecutionGitIdentity(t *testing.T) {
	key, err := defaultGitIdentity(context.Background(), gitSecretFixture(func(input *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		if aws.ToString(input.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/github" || aws.ToString(input.VersionStage) != "AWSCURRENT" {
			t.Fatal("wrong catalog reference")
		}
		return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"ssh_private_key":"-----BEGIN OPENSSH PRIVATE KEY-----\nsynthetic","github_token":"ignored"}`)}, nil
	}), "us-east-1", "biokeytic-io/release-board")
	if err != nil || len(key) == 0 {
		t.Fatal("fixture identity did not load")
	}
	_, err = defaultGitIdentity(context.Background(), gitSecretFixture(func(*secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		return nil, errors.New("synthetic credential diagnostic")
	}), "us-east-1", "biokeytic-io/release-board")
	if err != ErrGitUnavailable {
		t.Fatal("unexpected diagnostic")
	}
}

func TestVerifyPushedRemoteHeadUsesExactRefAndRevision(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	work, remote := filepath.Join(root, "work"), filepath.Join(root, "remote")
	git := func(args ...string) []byte {
		t.Helper()
		result, err := exec.CommandContext(ctx, "/usr/bin/git", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	git("init", "--quiet", work)
	git("init", "--quiet", "--bare", remote)
	git("-C", work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--quiet", "--allow-empty", "-m", "fixture")
	revision := strings.TrimSpace(string(git("-C", work, "rev-parse", "HEAD")))
	const ref = "refs/heads/crew/fixture"
	git("-C", work, "push", "--quiet", "--", remote, revision+":"+ref)
	output := git("ls-remote", "--exit-code", "--refs", "--", remote, ref)
	if !matchesRemoteHead(output, revision, ref) ||
		matchesRemoteHead(output, strings.Repeat("0", 40), ref) ||
		matchesRemoteHead(output, revision, ref+"-other") ||
		matchesRemoteHead(append(append([]byte{}, output...), output...), revision, ref) {
		t.Fatal("provider proof accepted a stale, substituted or ambiguous ref")
	}
}

func TestBoundGitProcessStopsDescendantsOnCancellation(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	command := exec.CommandContext(ctx, "/bin/sh", "-c", `(sleep 0.4; touch "$MARKER") & wait`) //nolint:gosec
	command.Env = []string{"PATH=/usr/bin:/bin", "MARKER=" + marker}
	start := time.Now()
	if _, err := runBoundGitProcess(command, true); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("cancelled Git process did not stop promptly: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Git child survived cancellation: %v", err)
	}
}
