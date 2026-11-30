package executionworkspace

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type gitSecretFixture func(*secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error)

func (s gitSecretFixture) GetSecretValue(_ context.Context, input *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return s(input)
}

func TestDefaultExecutionGitIdentity(t *testing.T) {
	key, err := defaultGitIdentity(context.Background(), gitSecretFixture(func(input *secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		if aws.ToString(input.SecretId) != "/desktopctl/dev/us-east-1/biokeytic-io/github" || aws.ToString(input.VersionStage) != "AWSCURRENT" {
			t.Fatal("wrong catalog reference")
		}
		return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(`{"ssh_private_key":"-----BEGIN OPENSSH PRIVATE KEY-----\nsynthetic","github_token":"ignored"}`)}, nil
	}), "us-east-1", "biokeytic-io/release-board")
	if err != nil || len(key) == 0 {
		t.Fatal("fixture identity did not load")
	}
	_, err = defaultGitIdentity(context.Background(), gitSecretFixture(func(*secretsmanager.GetSecretValueInput) (*secretsmanager.GetSecretValueOutput, error) {
		return nil, errors.New("synthetic credential diagnostic")
	}), "us-east-1", "biokeytic-io/release-board")
	if err != ErrGitUnavailable {
		t.Fatal("unexpected diagnostic")
	}
}
