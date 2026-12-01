package executionworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

func TestAuthorityDeliveryBindsInstanceVersionAndExpiry(t *testing.T) {
	clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	provision := "11111111-1111-4111-8111-111111111111"
	identity := AuthorityInstance{AccountID: "123456789012", Region: "us-east-1", InstanceID: "i-12345678901234567"}
	token := strings.Repeat("x", 43)
	digest := sha256.Sum256([]byte(token))
	ref := AuthorityDelivery{
		SecretARN: "arn:aws:secretsmanager:us-east-1:123456789012:secret:/desktopctl/dev/execution-authority/111111111111/" + provision + "-AbCdEf",
		VersionID: provision, TenantID: provision, ProvisionJobID: provision, LeaseID: provision, Generation: 1,
		InstanceID: identity.InstanceID, AuthorityDigest: hex.EncodeToString(digest[:]),
	}
	env := authorityEnvelope{AuthorityDelivery: ref, ExpiresAt: clock.Add(time.Minute), Authority: HostAuthorityConfig{Origin: "https://desktops.example.test", InstanceID: identity.InstanceID, Token: token}}
	reads, installs := 0, 0
	client := gitSecretFixture(func(request *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		reads++
		if aws.ToString(request.SecretId) != ref.SecretARN || aws.ToString(request.VersionId) != ref.VersionID {
			t.Fatal("wrong secret selection")
		}
		payload, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return &secretsmanager.GetSecretValueOutput{ARN: aws.String(ref.SecretARN), VersionId: aws.String(ref.VersionID), SecretString: aws.String(string(payload))}, nil
	})
	install := func(input io.Reader) (string, error) {
		installs++
		var actual HostAuthorityConfig
		if json.NewDecoder(input).Decode(&actual) != nil || actual != env.Authority {
			t.Fatal("wrong installer input")
		}
		return ref.AuthorityDigest, nil
	}
	ctx := context.Background()
	substituted := identity
	substituted.InstanceID = "i-11111111222222222"
	if _, err := RetrieveExecutionAuthority(ctx, ref, substituted, client, install, clock); err != ErrExecutionAuthority || reads != 0 {
		t.Fatal("substitute reached AWS")
	}
	if _, err := RetrieveExecutionAuthority(ctx, ref, identity, client, install, clock.Add(time.Minute)); err != ErrExecutionAuthority || installs != 0 {
		t.Fatal("expired envelope was installed")
	}
	if result, err := RetrieveExecutionAuthority(ctx, ref, identity, client, install, clock); err != nil || result != ref.AuthorityDigest || installs != 1 {
		t.Fatal("valid delivery did not return digest")
	}
	env.Generation++
	if _, err := RetrieveExecutionAuthority(ctx, ref, identity, client, install, clock); err != ErrExecutionAuthority || installs != 1 {
		t.Fatal("substituted generation was installed")
	}
}
