package executionworkspace

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// Run with a root UID in a disposable Linux container to exercise kernel DAC.
func TestExecutionUIDCannotTraverseBrokerDirectory(t *testing.T) {
	if socket := os.Getenv("DESKTOPCTL_FIXTURE_SOCKET"); socket != "" {
		if os.Geteuid() != 65534 {
			t.Fatal("fixture did not switch UID")
		}
		conn, err := net.Dial("unix", socket)
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, syscall.EACCES) {
			t.Fatalf("expected kernel EACCES, got %v", err)
		}
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("fixture requires root to switch test UID")
	}
	dir, err := os.MkdirTemp("", "desktopctl-socket-isolation-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	protected := filepath.Join(dir, "broker")
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(protected, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(protected, "execution-git.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), executable, "-test.run", "^TestExecutionUIDCannotTraverseBrokerDirectory$") //nolint:gosec
	cmd.Env = []string{"DESKTOPCTL_FIXTURE_SOCKET=" + socket}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cross-UID socket check failed: %v: %s", err, output)
	}
}
