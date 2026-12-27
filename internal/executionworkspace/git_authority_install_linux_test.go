package executionworkspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallExecutionAuthorityIsPrivateAndImmutable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("x", 43)
	input, err := json.Marshal(HostAuthorityConfig{Origin: "https://desktops.example.test", InstanceID: "i-12345678901234567", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(token))
	for range 2 {
		receipt, err := installHostAuthority(dir, strings.NewReader(string(input)))
		if err != nil || receipt != hex.EncodeToString(digest[:]) {
			t.Fatalf("missing digest-only installation receipt: %v (matched=%v)", err, receipt == hex.EncodeToString(digest[:]))
		}
	}
	path := filepath.Join(dir, "execution-authority.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("authority is not protected")
	}
	other := strings.ReplaceAll(string(input), token, strings.Repeat("y", 43))
	if receipt, err := installHostAuthority(dir, strings.NewReader(other)); err != ErrExecutionAuthority || receipt != "" {
		t.Fatal("conflicting authority overwrote the file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", path); err != nil {
		t.Fatal(err)
	}
	if _, err := installHostAuthority(dir, strings.NewReader(string(input))); err != ErrExecutionAuthority {
		t.Fatal("symlink was accepted")
	}
}
