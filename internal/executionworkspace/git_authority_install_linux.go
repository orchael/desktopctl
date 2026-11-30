package executionworkspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// InstallHostAuthority installs only on a prepared fresh host. The input is
// for a protected stream, never an SSM command argument or shell environment.
// A prior different credential is kept intact.
func InstallHostAuthority(input io.Reader) (string, error) {
	if os.Geteuid() != 0 || privateRootMarker("/run/desktopctl/execution-isolation-prepared") != nil {
		return "", ErrExecutionAuthority
	}
	return installHostAuthority("/etc/desktopctl", input)
}

func privateRootMarker(path string) error {
	var info unix.Stat_t
	if unix.Lstat(path, &info) != nil || info.Uid != 0 || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Mode&0777 != 0400 {
		return ErrExecutionAuthority
	}
	return nil
}

func installHostAuthority(dir string, input io.Reader) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", ErrExecutionAuthority
	}
	var state unix.Stat_t
	if unix.Lstat(dir, &state) != nil || state.Uid != uint32(os.Geteuid()) || state.Mode&unix.S_IFMT != unix.S_IFDIR || state.Mode&0022 != 0 {
		return "", ErrExecutionAuthority
	}
	payload, err := io.ReadAll(io.LimitReader(input, 4097))
	if err != nil || len(payload) > 4096 {
		return "", ErrExecutionAuthority
	}
	defer clear(payload)
	var authority HostAuthorityConfig
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&authority) != nil || decoder.Decode(new(any)) != io.EOF {
		return "", ErrExecutionAuthority
	}
	if _, err := DesktopsHostFence(authority, nil); err != nil {
		return "", ErrExecutionAuthority
	}
	expected := sha256.Sum256([]byte(authority.Token))
	target := filepath.Join(dir, "execution-authority.json")
	staged, err := os.CreateTemp(dir, ".execution-authority-")
	if err != nil {
		return "", ErrExecutionAuthority
	}
	defer func() { _ = staged.Close(); _ = os.Remove(staged.Name()) }()
	if _, err := staged.Write(payload); err != nil {
		return "", ErrExecutionAuthority
	}
	if err := staged.Sync(); err != nil {
		return "", ErrExecutionAuthority
	}
	if err := os.Link(staged.Name(), target); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", ErrExecutionAuthority
		}
		var existing unix.Stat_t
		if unix.Lstat(target, &existing) != nil || existing.Uid != uint32(os.Geteuid()) ||
			existing.Mode&unix.S_IFMT != unix.S_IFREG || existing.Mode&0777 != 0600 || existing.Size != int64(len(payload)) {
			return "", ErrExecutionAuthority
		}
		previous, err := os.ReadFile(target)
		if err != nil {
			return "", ErrExecutionAuthority
		}
		same := bytes.Equal(previous, payload)
		clear(previous)
		if !same {
			return "", ErrExecutionAuthority
		}
	}
	if err := syncGitDirectory(dir); err != nil {
		return "", ErrExecutionAuthority
	}
	return hex.EncodeToString(expected[:]), nil
}
