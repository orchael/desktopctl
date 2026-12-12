package provision

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExecutionIsolationProfileIsOptIn(t *testing.T) {
	rendered, err := RenderExecutionIsolationCloudInit()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		WriteFiles []map[string]string `json:"write_files"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(rendered, "#cloud-config\n")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.WriteFiles) != 2 {
		t.Fatal("missing preparation files")
	}
	script := doc.WriteFiles[0]["content"]
	for _, required := range []string{"desktop-execution", "--uid-owner", "169.254.169.254", "fd00:ec2::254", "sudo -l -U", "runuser", "-m 0700", "-m 0711 /var/lib/desktopctl/execution"} {
		if !strings.Contains(script, required) {
			t.Fatalf("missing isolation control %q", required)
		}
	}
	if strings.Contains(rendered, "get-secret-value") {
		t.Fatal("isolation preparation retrieves credentials")
	}
}

func TestExecutionCgroupDelegationIsBrokerOnly(t *testing.T) {
	rendered, err := RenderExecutionLaunchCloudInit("dev", "us-east-1", "biokeytic-io")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		WriteFiles  []map[string]string `json:"write_files"`
		RunCommands [][]string          `json:"runcmd"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(rendered, "#cloud-config\n")), &doc); err != nil {
		t.Fatal(err)
	}
	units := make(map[string]string)
	for _, file := range doc.WriteFiles {
		units[file["path"]] = file["content"]
	}
	broker := units["/etc/systemd/system/desktopctl-execution-broker.service"]
	work := units["/etc/systemd/system/desktopctl-execution-work@.service"]
	for _, field := range []string{"User=root\n", "Delegate=yes\n", "DelegateSubgroup=supervisor\n", "KillMode=control-group\n"} {
		if !strings.Contains(broker, field) {
			t.Errorf("broker missing %s", field)
		}
	}
	for _, field := range []string{"User=desktop-execution\n", "NoNewPrivileges=yes\n", "ProtectControlGroups=yes\n"} {
		if !strings.Contains(work, field) {
			t.Errorf("work unit missing %s", field)
		}
	}
	if strings.Contains(work, "Delegate=") || strings.Contains(work, "/sys/fs/cgroup") {
		t.Fatal("work unit received cgroup delegation or a mount override")
	}
	for _, command := range doc.RunCommands {
		if strings.Contains(strings.Join(command, " "), "execution-broker") || strings.Contains(strings.Join(command, " "), "execution-work") {
			t.Fatal("cloud-init enabled a broker or work unit")
		}
	}
}
