package executionworkspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

type HostAuthorityConfig struct {
	Origin     string `json:"origin"`
	InstanceID string `json:"instanceId"`
	Token      string `json:"token"`
}

var hostInstance = regexp.MustCompile(`^i-[0-9a-f]{8}([0-9a-f]{9})?$`)
var hostBearer = regexp.MustCompile(`^[A-Za-z0-9_-]{40,80}$`)

func ReadHostAuthority(path string) (HostAuthorityConfig, error) {
	configBytes, err := readRootPrivateFile(path)
	if err != nil {
		return HostAuthorityConfig{}, ErrExecutionAuthority
	}
	var cfg HostAuthorityConfig
	decoder := json.NewDecoder(bytes.NewReader(configBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return HostAuthorityConfig{}, ErrExecutionAuthority
	}
	return cfg, nil
}

// DesktopsHostFence authenticates each operation with a root-only token
// bound to its image isolation proof. Begin never retries. Finish may retry
// the same attempt after a lost response, but only after the effect returned.
func DesktopsHostFence(config HostAuthorityConfig, transport http.RoundTripper) (GitFence, error) {
	origin, err := url.Parse(config.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" ||
		!hostInstance.MatchString(config.InstanceID) || !hostBearer.MatchString(config.Token) {
		return nil, ErrExecutionAuthority
	}
	origin.Path = "/api/worker/jobs"
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, request GitRequest, run func(context.Context) error) error {
		if !request.valid() || request.Operation == "import" {
			return ErrFence
		}
		data, err := json.Marshal(request)
		if err != nil {
			return ErrFence
		}
		command := fmt.Sprintf("printf '%%s' '%s' | /usr/bin/base64 -d | /usr/local/bin/desktopctl execution-git", base64.StdEncoding.EncodeToString(data))
		digest := sha256.Sum256([]byte(command))
		var key [16]byte
		if _, err := rand.Read(key[:]); err != nil {
			return ErrFence
		}
		key[6] = key[6]&0x0f | 0x40
		key[8] = key[8]&0x3f | 0x80
		attempt := fmt.Sprintf("%x-%x-%x-%x-%x", key[:4], key[4:6], key[6:8], key[8:10], key[10:])
		send := func(ctx context.Context, action string) bool {
			body := map[string]string{
				"action": action, "id": request.RequestID, "workerId": attempt, "environment": "dev",
				"instanceId": config.InstanceID, "commandDigest": hex.EncodeToString(digest[:]),
			}
			if action == "executionGitHostFinish" && request.Operation == "push_verified" {
				// This call only follows successful GitHub ref verification
				// inside the protected broker, under this exact host attempt.
				body["providerHead"] = request.Revision
			}
			payload, err := json.Marshal(body)
			if err != nil {
				return false
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin.String(), bytes.NewReader(payload))
			if err != nil {
				return false
			}
			req.Header.Set("Authorization", "Bearer "+config.Token)
			req.Header.Set("Content-Type", "application/json")
			response, err := client.Do(req)
			if err != nil {
				return false
			}
			defer func() { _ = response.Body.Close() }()
			var result struct {
				Accepted bool `json:"accepted"`
			}
			decoder := json.NewDecoder(io.LimitReader(response.Body, 1024))
			decoder.DisallowUnknownFields()
			return response.StatusCode == http.StatusOK && decoder.Decode(&result) == nil && decoder.Decode(new(any)) == io.EOF && result.Accepted
		}
		if !send(ctx, "executionGitHostBegin") {
			return ErrFence
		}
		if err := ctx.Err(); err != nil {
			return ErrFence
		}
		if err := run(ctx); err != nil || ctx.Err() != nil {
			return ErrGitUnavailable
		}
		for range 2 {
			if send(ctx, "executionGitHostFinish") {
				return nil
			}
		}
		return ErrGitUnavailable
	}, nil
}
