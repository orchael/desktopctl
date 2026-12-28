package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	bridgev1 "github.com/orchael/bridgectl/gen/bridge/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

func testCertificate(t *testing.T, parent *x509.Certificate, parentKey ed25519.PrivateKey, name string, usage x509.ExtKeyUsage) ([]byte, []byte, *x509.Certificate, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{usage},
		IsCA:        parent == nil, BasicConstraintsValid: true,
	}
	if usage == x509.ExtKeyUsageServerAuth {
		template.DNSNames = []string{name}
	}
	if parent == nil {
		parent, parentKey = template, private
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), parsed, private
}

func TestNewClientAuthenticatesMTLSAndJWT(t *testing.T) {
	dir := t.TempDir()
	caPEM, _, ca, caKey := testCertificate(t, nil, nil, "test-ca", x509.ExtKeyUsageAny)
	serverPEM, serverKey, _, _ := testCertificate(t, ca, caKey, "bridge.local", x509.ExtKeyUsageServerAuth)
	clientPEM, clientKey, _, _ := testCertificate(t, ca, caKey, "local-client", x509.ExtKeyUsageClientAuth)
	_, jwtKey, _, jwtPrivate := testCertificate(t, nil, nil, "jwt", x509.ExtKeyUsageAny)
	for name, data := range map[string][]byte{
		"ca-bundle.crt": caPEM, "local-client.crt": clientPEM,
		"local-client.key": clientKey, "jwt-signing.key": jwtKey,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	serverPair, err := tls.X509KeyPair(serverPEM, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{serverPair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS12})),
		grpc.UnaryInterceptor(func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			md, ok := metadata.FromIncomingContext(ctx)
			authorization := strings.Join(md.Get("authorization"), "")
			if !ok || !strings.HasPrefix(authorization, "Bearer ") {
				t.Error("bridge request omitted JWT authorization")
			} else if _, err := jwt.Parse(strings.TrimPrefix(authorization, "Bearer "), func(_ *jwt.Token) (any, error) {
				return jwtPrivate.Public(), nil
			}, jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithIssuer("local"), jwt.WithAudience("bridge")); err != nil {
				t.Errorf("bridge request carried invalid JWT: %v", err)
			}
			return handler(ctx, request)
		}),
	)
	bridgev1.RegisterBridgeServiceServer(server, &testBridge{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	client, err := NewClient(listener.Addr().String(), dir, "bridge.local")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := client.Status(ctx)
	if err != nil || status["status"] != "healthy" {
		t.Fatalf("authenticated status: %v, %v", status, err)
	}
	badClient, err := NewClient(listener.Addr().String(), dir, "wrong.local")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = badClient.Close() })
	badCtx, badCancel := context.WithTimeout(context.Background(), time.Second)
	defer badCancel()
	if _, err := badClient.Status(badCtx); err == nil {
		t.Fatal("accepted invalid TLS server name")
	}
}
