package executionworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/sys/unix"
)

var ErrExecutionAuthority = errors.New("execution host has no authoritative lease fence")
var ErrBridgeWorkUnavailable = errors.New("isolated Bridge work has no authenticated provider transport")

type executionHostConfig struct {
	Region       string `json:"region"`
	GitHubSecret string `json:"githubSecret"`
	AgentSecret  string `json:"agentSecret"`
	BridgeSecret string `json:"bridgeSecret"`
}

var defaultGitReference = regexp.MustCompile(`^/desktopctl/dev/[a-z]{2}-[a-z]+-[0-9]+/[a-z0-9][a-z0-9-]{0,38}/github$`)

func parseExecutionHostConfig(data []byte) (executionHostConfig, error) {
	var cfg executionHostConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF || !gitAWSRegion.MatchString(cfg.Region) ||
		!defaultGitReference.MatchString(cfg.GitHubSecret) || !strings.HasPrefix(cfg.GitHubSecret, "/desktopctl/dev/"+cfg.Region+"/") {
		return executionHostConfig{}, ErrGitUnavailable
	}
	prefix := strings.TrimSuffix(cfg.GitHubSecret, "github")
	if cfg.AgentSecret != prefix+"agents" || cfg.BridgeSecret != prefix+"bridgectl" {
		return executionHostConfig{}, ErrGitUnavailable
	}
	return cfg, nil
}

func readRootPrivateFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrGitUnavailable
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Uid != 0 || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0777 != 0600 || stat.Size > 4096 {
		return nil, ErrGitUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(data) > 4096 {
		return nil, ErrGitUnavailable
	}
	return data, nil
}

func readExecutionHostConfig(path string) (executionHostConfig, error) {
	data, err := readRootPrivateFile(path)
	if err != nil {
		return executionHostConfig{}, err
	}
	return parseExecutionHostConfig(data)
}

// RunExecutionHost starts the staged broker only with a trusted live fence.
// Neither AWS configuration discovery nor any credential fetch runs without it.
func RunExecutionHost(ctx context.Context, path string, fence GitFence, clientForRegion func(context.Context, string) (ExecutionSecrets, error)) error {
	if fence == nil || clientForRegion == nil {
		return ErrExecutionAuthority
	}
	if os.Geteuid() != 0 {
		return ErrGitUnavailable
	}
	cfg, err := readExecutionHostConfig(path)
	if err != nil {
		return err
	}
	client, err := clientForRegion(ctx, cfg.Region)
	if err != nil || client == nil {
		return ErrGitUnavailable
	}
	authorized := func(ctx context.Context, r GitRequest, run func(context.Context) error) error {
		owner, _, _ := strings.Cut(r.Repository, "/")
		if r.Branch != "crew/"+r.LeaseID || cfg.GitHubSecret != "/desktopctl/dev/"+cfg.Region+"/"+strings.ToLower(owner)+"/github" {
			return ErrFence
		}
		return fence(ctx, r, run)
	}
	return ListenStagedGitBroker(ctx, "/run/desktopctl/execution-git.sock", "/var/lib/desktopctl/execution-git/ledger", HostGitStageRoot, cfg.Region, client, authorized)
}

// RunIsolatedBridgeWork accepts only the dedicated UID under no-new-privileges.
// The injected Bridge transport supplies provider access without passing AWS,
// GitHub or Bridge enrollment credentials to this process.
func RunIsolatedBridgeWork(ctx context.Context, lease string, start func(context.Context, string) error) error {
	if !leasePattern.MatchString(lease) {
		return ErrFence
	}
	if start == nil {
		return ErrBridgeWorkUnavailable
	}
	account, err := user.Lookup("desktop-execution")
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	if uidErr != nil || gidErr != nil || uid <= 0 || gid <= 0 || os.Geteuid() != uid || os.Getegid() != gid {
		return ErrBridgeWorkUnavailable
	}
	noNewPrivs, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil || noNewPrivs != 1 {
		return ErrBridgeWorkUnavailable
	}
	if err := start(ctx, lease); err != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}

// LoadExecutionProviderCredentials adapts the existing agents secret for a
// protected provider transport. Only recognized provider credentials cross it.
func LoadExecutionProviderCredentials(ctx context.Context, client ExecutionSecrets, config []byte) (map[string]string, error) {
	cfg, err := parseExecutionHostConfig(config)
	if err != nil || client == nil {
		return nil, ErrBridgeWorkUnavailable
	}
	result, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(cfg.AgentSecret), VersionStage: aws.String("AWSCURRENT"),
	})
	if err != nil || result == nil || result.SecretString == nil || len(*result.SecretString) > 65536 {
		return nil, ErrBridgeWorkUnavailable
	}
	var source map[string]json.RawMessage
	if json.Unmarshal([]byte(*result.SecretString), &source) != nil {
		return nil, ErrBridgeWorkUnavailable
	}
	providers := map[string]string{}
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_AUTH", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		raw := source[key]
		var value string
		if json.Unmarshal(raw, &value) != nil && key == "CODEX_AUTH" && len(raw) > 0 && raw[0] == '{' {
			var compact bytes.Buffer
			if json.Compact(&compact, raw) == nil {
				value = compact.String()
			}
		}
		if value != "" && !strings.ContainsAny(value, "\x00\r\n") {
			providers[key] = value
		}
	}
	if len(providers) == 0 {
		return nil, ErrBridgeWorkUnavailable
	}
	return providers, nil
}
