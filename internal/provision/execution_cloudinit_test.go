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
