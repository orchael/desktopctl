package provision

import (
	_ "embed"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed execution_isolation.sh
var executionIsolationScript string

// RenderExecutionIsolationCloudInit renders the dedicated execution-isolation
// preparation profile. Standard desktop creation uses RenderCloudInit.
func RenderExecutionIsolationCloudInit() (string, error) {
	payload := map[string]any{
		"write_files": []map[string]string{{
			"path":  "/usr/local/libexec/desktopctl-execution-isolation",
			"owner": "root:root", "permissions": "0700", "content": executionIsolationScript,
		}, {
			"path":  "/etc/systemd/system/desktopctl-execution-isolation.service",
			"owner": "root:root", "permissions": "0644",
			"content": `[Unit]
Description=Prepare dedicated desktop execution isolation
After=network-online.target
Wants=network-online.target
[Service]
Type=oneshot
ExecStart=/usr/local/libexec/desktopctl-execution-isolation
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
`,
		}},
		"runcmd": [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", "--now", "desktopctl-execution-isolation.service"}},
	}
	rendered, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "#cloud-config\n" + string(rendered) + "\n", nil
}

var executionRegion = regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]+$`)
var executionOwner = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)
var executionBridgePackageVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+~:-]{0,127}$`)

// RenderExecutionLaunchCloudInit emits the separately selected launch profile.
// Only the preparation service is enabled. The trusted launcher must start
// the broker and work units after validating the image and the lease fence.
func RenderExecutionLaunchCloudInit(environment, region, owner string) (string, error) {
	if environment != "dev" || !executionRegion.MatchString(region) || !executionOwner.MatchString(owner) {
		return "", errors.New("execution-v1 preview requires --env dev, a configured AWS region and --github-owner")
	}
	prepared, err := RenderExecutionIsolationCloudInit()
	if err != nil {
		return "", err
	}
	var payload struct {
		WriteFiles  []map[string]string `json:"write_files"`
		RunCommands [][]string          `json:"runcmd"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(prepared, "#cloud-config\n")), &payload); err != nil {
		return "", err
	}
	prefix := "/desktopctl/dev/" + region + "/" + strings.ToLower(owner) + "/"
	refs, err := json.Marshal(map[string]string{
		"region": region, "githubSecret": prefix + "github", "agentSecret": prefix + "agents", "bridgeSecret": prefix + "bridgectl",
	})
	if err != nil {
		return "", err
	}
	payload.WriteFiles = append(payload.WriteFiles, map[string]string{
		"path": "/etc/desktopctl/execution-bootstrap.json", "owner": "root:root", "permissions": "0600", "content": string(refs),
	}, map[string]string{
		"path": "/etc/systemd/system/desktopctl-execution-broker.service", "owner": "root:root", "permissions": "0644",
		"content": `[Unit]
Description=Privileged protected execution broker
Requires=desktopctl-execution-isolation.service
After=desktopctl-execution-isolation.service
[Service]
User=root
Group=root
UMask=0077
LimitCORE=0
NoNewPrivileges=yes
Delegate=yes
DelegateSubgroup=supervisor
KillMode=control-group
ExecStartPre=/usr/bin/test -f /run/desktopctl/execution-isolation-prepared
ExecStart=/usr/local/bin/desktopctl execution-host
`,
	}, map[string]string{
		"path": "/etc/systemd/system/desktopctl-execution-work@.service", "owner": "root:root", "permissions": "0644",
		"content": `[Unit]
Description=Isolated Bridge work for execution lease %i
Requires=desktopctl-execution-broker.service
After=desktopctl-execution-broker.service
[Service]
User=desktop-execution
Group=desktop-execution
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
CapabilityBoundingSet=
AmbientCapabilities=
IPAddressDeny=169.254.169.254/32 fd00:ec2::254/128
InaccessiblePaths=/run/desktopctl /var/lib/desktopctl/execution-git /etc/desktopctl/execution-bootstrap.json
ReadWritePaths=/var/lib/desktopctl/execution /var/lib/desktopctl/execution-work
ExecStart=/usr/local/bin/desktopctl execution-bridge-work %i
`,
	})
	rendered, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "#cloud-config\n" + string(rendered) + "\n", nil
}

// RenderExecutionCreateCloudInit prepares confinement before the ordinary
// enrollment service. The standard bootstrap receives no repository or
// provider credential input. The isolated Bridge work unit stays disabled.
func RenderExecutionCreateCloudInit(cfg *BootstrapConfig) (string, error) {
	if cfg == nil || cfg.BridgeEnrollmentSecretPath == "" || len(cfg.Repos) != 0 ||
		cfg.GitHubSecretPath != "" || cfg.AgentSecretPath != "" || len(cfg.DesktopSecretPaths) != 0 ||
		cfg.DesktopProfile != "" || cfg.ProfileSecretPath != "" || len(cfg.NPMGitHubScopes) != 0 ||
		cfg.SSHPublicKey != "" || cfg.PublicNoVNC || !cfg.NoDNS || !cfg.PackagesPreInstalled ||
		cfg.TailscaleNetwork != "" || cfg.StepCAServerDNS != "" ||
		!executionBridgePackageVersion.MatchString(cfg.BridgePackageVersion) {
		return "", errors.New("unsafe execution CREATE bootstrap")
	}
	isolation, err := RenderExecutionLaunchCloudInit("dev", cfg.AWSRegion, cfg.GitHubOwner)
	if err != nil {
		return "", err
	}
	standard, err := RenderCloudInit(cfg)
	if err != nil {
		return "", err
	}
	var base, dedicated map[string]any
	if err := yaml.Unmarshal([]byte(standard), &base); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(isolation, "#cloud-config\n")), &dedicated); err != nil {
		return "", err
	}
	for _, key := range []string{"write_files", "runcmd"} {
		original, _ := base[key].([]any)
		added, _ := dedicated[key].([]any)
		if len(added) == 0 || (key == "runcmd" && len(original) == 0) {
			return "", errors.New("missing execution bootstrap commands")
		}
		if key == "runcmd" {
			added = append([]any{"set -e"}, added...)
		}
		base[key] = append(added, original...)
	}
	rendered, err := yaml.Marshal(base)
	if err != nil {
		return "", err
	}
	return "#cloud-config\n" + string(rendered), nil
}
