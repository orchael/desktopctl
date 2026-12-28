package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	bridgev1 "github.com/orchael/bridgectl/gen/bridge/v1"
	"github.com/orchael/bridgectl/pkg/bridgeclient"
	"google.golang.org/grpc"
)

type testBridge struct {
	bridgev1.UnimplementedBridgeServiceServer
	started *bridgev1.StartSessionRequest
	stopped *bridgev1.StopSessionRequest
}

func (s *testBridge) Health(context.Context, *bridgev1.HealthRequest) (*bridgev1.HealthResponse, error) {
	return &bridgev1.HealthResponse{Status: "healthy", ServerVersion: "1.13.2"}, nil
}

func (s *testBridge) ListProviders(context.Context, *bridgev1.ListProvidersRequest) (*bridgev1.ListProvidersResponse, error) {
	return &bridgev1.ListProvidersResponse{Providers: []*bridgev1.ProviderInfo{{Provider: "codex", Available: true}}}, nil
}

func (s *testBridge) StartSession(_ context.Context, r *bridgev1.StartSessionRequest) (*bridgev1.StartSessionResponse, error) {
	s.started = r
	return &bridgev1.StartSessionResponse{SessionId: "session-1", Status: bridgev1.SessionStatus_SESSION_STATUS_RUNNING}, nil
}

func (s *testBridge) StopSession(_ context.Context, r *bridgev1.StopSessionRequest) (*bridgev1.StopSessionResponse, error) {
	s.stopped = r
	return &bridgev1.StopSessionResponse{Status: bridgev1.SessionStatus_SESSION_STATUS_STOPPED}, nil
}

func (s *testBridge) ListSessions(context.Context, *bridgev1.ListSessionsRequest) (*bridgev1.ListSessionsResponse, error) {
	return &bridgev1.ListSessionsResponse{Sessions: []*bridgev1.GetSessionResponse{{SessionId: "session-1", Provider: "codex", RepoPath: "/workspace/app", Status: bridgev1.SessionStatus_SESSION_STATUS_RUNNING}}}, nil
}

func TestClientUsesBridgeGRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	fake := &testBridge{}
	bridgev1.RegisterBridgeServiceServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	rpc, err := bridgeclient.New(bridgeclient.WithTarget(listener.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{bridge: rpc}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	status, err := c.Status(ctx)
	if err != nil || status["status"] != "healthy" {
		t.Fatalf("status: %v, %v", status, err)
	}
	providers, err := c.Providers(ctx)
	if err != nil || len(providers) != 1 || providers[0].Name != "codex" || !providers[0].Available {
		t.Fatalf("providers: %v, %v", providers, err)
	}
	session, err := c.StartSession(ctx, "echo", "/workspace/app")
	if err != nil || session.ID != "session-1" || session.Status != "running" {
		t.Fatalf("start: %v, %v", session, err)
	}
	if fake.started.GetProvider() != "echo" || fake.started.GetRepoPath() != "/workspace/app" || uuid.Validate(fake.started.GetSessionId()) != nil {
		t.Fatalf("start request: %v", fake.started)
	}
	sessions, err := c.ListSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].Repo != "/workspace/app" {
		t.Fatalf("sessions: %v, %v", sessions, err)
	}
	if err := c.StopSession(ctx, session.ID); err != nil || fake.stopped.GetSessionId() != session.ID {
		t.Fatalf("stop: %v, %v", fake.stopped, err)
	}
}

func credentialArchive(t *testing.T, overrideName string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for name := range credentialFiles {
		if name == "certs/local-client.key" && overrideName != "" {
			name = overrideName
		}
		data := []byte("test credential")
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte("desktop.example.com\n")
	if err := w.WriteHeader(&tar.Header{Name: "server.name", Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUnpackCredentialsRejectsUnexpectedEntriesAndKeepsKeysPrivate(t *testing.T) {
	dir := t.TempDir()
	name, err := unpackCredentials(credentialArchive(t, ""), dir)
	if err != nil || name != "desktop.example.com" {
		t.Fatalf("valid archive: %q, %v", name, err)
	}
	for _, local := range credentialFiles {
		info, err := os.Stat(filepath.Join(dir, local))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("credential permissions for %s: %v, %v", local, info, err)
		}
	}
	if _, err := unpackCredentials(credentialArchive(t, "../../escape"), t.TempDir()); err == nil || !strings.Contains(err.Error(), "unexpected entry") {
		t.Fatalf("unexpected archive entry accepted: %v", err)
	}
}
