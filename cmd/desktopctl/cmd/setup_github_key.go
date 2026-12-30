package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"golang.org/x/crypto/ssh"
)

// ensureGitHubSSHKeyRegistered repairs a stored key that was removed from the
// token owner's GitHub account. A reused secret must be verified before setup
// can treat it as ready for private repository clones.
func ensureGitHubSSHKeyRegistered(ctx context.Context, token, owner, privateKey, publicKey string) error {
	signer, err := ssh.ParsePrivateKey([]byte(privateKey))
	if err != nil {
		return fmt.Errorf("stored GitHub SSH private key is invalid: %w", err)
	}
	provided, _, _, _, err := ssh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil {
		return fmt.Errorf("stored GitHub SSH public key is invalid: %w", err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), provided.Marshal()) {
		return fmt.Errorf("stored GitHub SSH public key does not match its private key")
	}

	client := &http.Client{Timeout: 15 * time.Second}
	for page := 1; page <= 10; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			fmt.Sprintf("%s/user/keys?per_page=100&page=%d", githubAPIBase, page), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("list GitHub SSH keys: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("cannot list GitHub SSH keys (HTTP %d); use a token with admin:public_key or Git SSH keys read/write permission", resp.StatusCode)
		}
		var keys []struct {
			Key string `json:"key"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&keys)
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("decode GitHub SSH keys: %w", err)
		}
		for _, key := range keys {
			registered, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key.Key))
			if err != nil {
				return fmt.Errorf("invalid GitHub SSH key list response: %w", err)
			}
			if bytes.Equal(registered.Marshal(), provided.Marshal()) {
				return nil
			}
		}
		if len(keys) < 100 {
			return registerGitHubSSHKey(ctx, token, "desktopctl/"+owner, publicKey)
		}
	}
	return fmt.Errorf("GitHub SSH key list exceeds 1000 entries; verify the stored key manually")
}
