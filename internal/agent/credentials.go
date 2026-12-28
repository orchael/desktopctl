package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const credentialsLimit = 256 << 10

// Only these bridge management credentials are transferred. The server and CA
// private keys remain on the desktop. The resulting directory is removed by
// the caller after the agent command finishes.
var credentialFiles = map[string]string{
	"certs/ca-bundle.crt":    "ca-bundle.crt",
	"certs/local-client.crt": "local-client.crt",
	"certs/local-client.key": "local-client.key",
	"certs/jwt-signing.key":  "jwt-signing.key",
}

// FetchCredentials reads the bridge's local management identity over the same
// authenticated SSH connection used to administer the desktop. SSH stdout is
// never included in errors or logs because it contains private keys.
func FetchCredentials(ctx context.Context, host, keyPath string, trustHost bool, port int, hostAlias string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	validHost := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	if !validHost.MatchString(host) || keyPath == "" || port < 0 || port > 65535 || (hostAlias != "" && !validHost.MatchString(hostAlias)) {
		return "", "", errors.New("SSH hostname and key path are required for bridge credentials")
	}
	args := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-i", keyPath}
	if port != 0 {
		args = append(args, "-p", fmt.Sprint(port))
	}
	if hostAlias != "" {
		args = append(args, "-o", "HostKeyAlias="+hostAlias)
	}
	if trustHost {
		args = append(args, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null")
	}
	args = append(args, "ubuntu@"+host,
		"tar -C /home/ubuntu/.config/bridgectl -cf - certs/ca-bundle.crt certs/local-client.crt certs/local-client.key certs/jwt-signing.key server.name")
	cmd := exec.CommandContext(ctx, "ssh", args...) //nolint:gosec
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", fmt.Errorf("open bridge credential stream: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", "", fmt.Errorf("start SSH bridge credential transfer: %w", err)
	}
	var archive bytes.Buffer
	_, readErr := io.Copy(&archive, io.LimitReader(stdout, credentialsLimit+1))
	if readErr != nil || archive.Len() > credentialsLimit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", "", errors.New("bridge credential transfer exceeded size limit or failed")
	}
	if err := cmd.Wait(); err != nil {
		return "", "", fmt.Errorf("read bridge credentials over SSH: %w", err)
	}
	dir, err := os.MkdirTemp("", "desktopctl-bridge-credentials-")
	if err != nil {
		return "", "", err
	}
	serverName, err := unpackCredentials(archive.Bytes(), dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", "", err
	}
	return dir, serverName, nil
}

func unpackCredentials(archive []byte, dir string) (string, error) {
	reader := tar.NewReader(bytes.NewReader(archive))
	seen := make(map[string]bool)
	serverName := ""
	for {
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read bridge credential archive: %w", err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		localName, expected := credentialFiles[name]
		if (name != "server.name" && !expected) || h.Typeflag != tar.TypeReg || seen[name] || h.Size <= 0 || h.Size > 64<<10 {
			return "", errors.New("bridge credential archive contains an unexpected entry")
		}
		seen[name] = true
		data, err := io.ReadAll(reader)
		if err != nil {
			return "", fmt.Errorf("read bridge credential entry: %w", err)
		}
		if name == "server.name" {
			serverName = strings.TrimSpace(string(data))
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, localName), data, 0o600); err != nil {
			return "", fmt.Errorf("write temporary bridge credential: %w", err)
		}
	}
	for name := range credentialFiles {
		if !seen[name] {
			return "", fmt.Errorf("bridge credential archive missing %s", name)
		}
	}
	if !seen["server.name"] || len(serverName) > 253 || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`).MatchString(serverName) {
		return "", errors.New("bridge credential archive has no valid TLS server name")
	}
	return serverName, nil
}
