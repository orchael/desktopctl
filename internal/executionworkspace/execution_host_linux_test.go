package executionworkspace

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

const hostFixture = `{"region":"us-east-1","githubSecret":"/desktopctl/dev/us-east-1/biokeytic-io/github","agentSecret":"/desktopctl/dev/us-east-1/biokeytic-io/agents","bridgeSecret":"/desktopctl/dev/us-east-1/biokeytic-io/bridgectl"}`

func TestExecutionEntrypointsFailClosed(t *testing.T) {
	ctx := context.Background()
	if err := RunExecutionHost(ctx, "/missing-test-config", nil, func(context.Context, string) (ExecutionSecrets, error) {
		t.Fatal("credential client initialized without a fence")
		return nil, nil
	}); err != ErrExecutionAuthority {
		t.Fatal(err)
	}
	if err := RunIsolatedBridgeWork(ctx, "11111111-1111-1111-1111-111111111111", nil); err != ErrBridgeWorkUnavailable {
		t.Fatal(err)
	}
	if err := RunIsolatedBridgeWork(ctx, "11111111-1111-1111-1111-111111111111", func(context.Context, string) error {
		t.Fatal("work started outside its configured run UID and systemd restrictions")
		return nil
	}); err != ErrBridgeWorkUnavailable {
		t.Fatal(err)
	}
}

func TestExecutionProviderSecretIsScoped(t *testing.T) {
	client := gitSecretFixture(func(input *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		if aws.ToString(input.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/agents" || aws.ToString(input.VersionStage) != "AWSCURRENT" {
			t.Fatal("wrong secret or version")
		}
		return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"OPENAI_API_KEY":"fixture-provider","CODEX_AUTH":{"api":"fixture-codex"},"AWS_SECRET_ACCESS_KEY":"cloud","GITHUB_TOKEN":"github","BRIDGE_TOKEN":"bridge","GOOGLE_API_KEY":"invalid\nvalue"}`)}, nil
	})
	keys, err := LoadExecutionProviderCredentials(context.Background(), client, []byte(hostFixture))
	if err != nil || !reflect.DeepEqual(keys, map[string]string{"OPENAI_API_KEY": "fixture-provider", "CODEX_AUTH": `{"api":"fixture-codex"}`}) {
		t.Fatal("unexpected provider credential set")
	}
	var cfg map[string]string
	if err := json.Unmarshal([]byte(hostFixture), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["agentSecret"] = "/desktopctl/dev/us-east-1/other/agents"
	bad, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadExecutionProviderCredentials(context.Background(), client, bad); err != ErrBridgeWorkUnavailable {
		t.Fatal("cross-owner agent reference accepted")
	}
}
