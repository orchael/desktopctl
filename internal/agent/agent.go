package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	bridgev1 "github.com/orchael/bridgectl/gen/bridge/v1"
	"github.com/orchael/bridgectl/pkg/bridgeclient"
)

// Session represents a bridgectl session.
type Session struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Repo     string `json:"repo"`
	Status   string `json:"status"`
}

// ProviderInfo describes an available agent provider.
type ProviderInfo struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

// Client speaks bridgectl's authenticated gRPC protocol through a local tunnel.
type Client struct {
	bridge *bridgeclient.Client
}

// NewClient uses short-lived, SSH-retrieved management credentials for the
// desktop's bridge. The tunnel carries TLS; it never disables verification.
func NewClient(address, credentialsDir, serverName string) (*Client, error) {
	client, err := bridgeclient.New(
		bridgeclient.WithTarget(address),
		bridgeclient.WithTimeout(30*time.Second),
		bridgeclient.WithMTLS(bridgeclient.MTLSConfig{
			CABundlePath: filepath.Join(credentialsDir, "ca-bundle.crt"),
			CertPath:     filepath.Join(credentialsDir, "local-client.crt"),
			KeyPath:      filepath.Join(credentialsDir, "local-client.key"),
			ServerName:   serverName,
		}),
		bridgeclient.WithJWT(bridgeclient.JWTConfig{
			PrivateKeyPath: filepath.Join(credentialsDir, "jwt-signing.key"),
			Issuer:         "local",
			Audience:       "bridge",
			TTL:            5 * time.Minute,
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("configure bridge gRPC client: %w", err)
	}
	return &Client{bridge: client}, nil
}

func (c *Client) Close() error { return c.bridge.Close() }

// Status returns the bridge liveness status.
func (c *Client) Status(ctx context.Context) (map[string]any, error) {
	resp, err := c.bridge.Health(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": resp.GetStatus(), "server_version": resp.GetServerVersion()}, nil
}

// Providers returns the list of configured agent providers.
func (c *Client) Providers(ctx context.Context) ([]ProviderInfo, error) {
	resp, err := c.bridge.ListProviders(ctx)
	if err != nil {
		return nil, err
	}
	providers := make([]ProviderInfo, 0, len(resp.GetProviders()))
	for _, p := range resp.GetProviders() {
		providers = append(providers, ProviderInfo{Name: p.GetProvider(), Available: p.GetAvailable()})
	}
	return providers, nil
}

// StartSession starts a new agent session without attaching the CLI terminal.
func (c *Client) StartSession(ctx context.Context, provider, repo string) (*Session, error) {
	resp, err := c.bridge.StartSession(ctx, &bridgev1.StartSessionRequest{
		ProjectId: "local", SessionId: uuid.NewString(), Provider: provider, RepoPath: repo,
		InitialCols: 80, InitialRows: 24,
	})
	if err != nil {
		return nil, err
	}
	return &Session{ID: resp.GetSessionId(), Provider: provider, Repo: repo, Status: sessionStatus(resp.GetStatus())}, nil
}

// StopSession stops a running session.
func (c *Client) StopSession(ctx context.Context, sessionID string) error {
	_, err := c.bridge.StopSession(ctx, &bridgev1.StopSessionRequest{SessionId: sessionID})
	return err
}

// ListSessions returns all active sessions.
func (c *Client) ListSessions(ctx context.Context) ([]Session, error) {
	resp, err := c.bridge.ListSessions(ctx, &bridgev1.ListSessionsRequest{})
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, 0, len(resp.GetSessions()))
	for _, s := range resp.GetSessions() {
		sessions = append(sessions, Session{ID: s.GetSessionId(), Provider: s.GetProvider(), Repo: s.GetRepoPath(), Status: sessionStatus(s.GetStatus())})
	}
	return sessions, nil
}

func sessionStatus(status bridgev1.SessionStatus) string {
	return strings.ToLower(strings.TrimPrefix(status.String(), "SESSION_STATUS_"))
}
