package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/orchael/desktopctl/internal/packer"
)

var executionWebRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)

func prepareExecutionWeb(candidate bool, web packer.ExecutionWeb) (packer.ExecutionWeb, error) {
	if web == (packer.ExecutionWeb{}) {
		return web, nil
	}
	if !candidate || !executionWebRevision.MatchString(web.Revision) {
		return packer.ExecutionWeb{}, fmt.Errorf("local desktop-web inputs require a private execution candidate and a full reviewed source commit")
	}
	for _, artifact := range []struct {
		path *string
		hash string
		name string
	}{
		{&web.Package, web.PackageSHA, "package"},
		{&web.Lockfile, web.LockfileSHA, "lockfile"},
	} {
		path, err := verifyExecutionWebFile(*artifact.path, artifact.hash)
		if err != nil {
			return packer.ExecutionWeb{}, fmt.Errorf("desktop-web %s: %w", artifact.name, err)
		}
		*artifact.path = path
	}
	return web, nil
}

func verifyExecutionWebFile(path, expected string) (string, error) {
	if path == "" || expected == "" {
		return "", fmt.Errorf("a local file and reviewed SHA-256 are required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("expected a nonempty regular file")
	}
	file, err := os.Open(absolute)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return "", fmt.Errorf("SHA-256 mismatch")
	}
	return absolute, nil
}
