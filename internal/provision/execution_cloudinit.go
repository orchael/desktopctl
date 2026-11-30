package provision

import (
	_ "embed"
	"encoding/json"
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
