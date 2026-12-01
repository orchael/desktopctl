package executionworkspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

type AuthorityDelivery struct {
	SecretARN       string `json:"secretArn"`
	VersionID       string `json:"versionId"`
	TenantID        string `json:"tenantId"`
	ProvisionJobID  string `json:"provisionJobId"`
	LeaseID         string `json:"leaseId"`
	Generation      int32  `json:"generation"`
	InstanceID      string `json:"instanceId"`
	AuthorityDigest string `json:"authorityDigest"`
}
type AuthorityInstance struct{ AccountID, Region, InstanceID string }

type authorityEnvelope struct {
	AuthorityDelivery
	ExpiresAt time.Time           `json:"expiresAt"`
	Authority HostAuthorityConfig `json:"authority"`
}

var deliveryPath = regexp.MustCompile(`^/desktopctl/dev/execution-authority/[0-9a-f]{12}/[0-9a-f-]{36}-[A-Za-z0-9]{6}$`)
var accountNumber = regexp.MustCompile(`^[0-9]{12}$`)

// RetrieveExecutionAuthority uses the instance identity and one exact
// Secrets Manager ARN/version. The secret goes directly to the local installer.
func RetrieveExecutionAuthority(ctx context.Context, request AuthorityDelivery, instance AuthorityInstance,
	client ExecutionSecrets, install func(io.Reader) (string, error), now time.Time) (string, error) {
	prefix := "arn:aws:secretsmanager:" + instance.Region + ":" + instance.AccountID + ":secret:"
	tail, matched := strings.CutPrefix(request.SecretARN, prefix)
	organization := strings.ReplaceAll(request.TenantID, "-", "")
	if len(organization) != 32 {
		return "", ErrExecutionAuthority
	}
	if !matched || !deliveryPath.MatchString(tail) ||
		!strings.HasPrefix(tail, "/desktopctl/dev/execution-authority/"+organization[:12]+"/"+request.ProvisionJobID+"-") ||
		!accountNumber.MatchString(instance.AccountID) || !gitAWSRegion.MatchString(instance.Region) ||
		request.InstanceID != instance.InstanceID || !hostInstance.MatchString(request.InstanceID) ||
		!leasePattern.MatchString(request.VersionID) || !leasePattern.MatchString(request.TenantID) ||
		!leasePattern.MatchString(request.ProvisionJobID) || !leasePattern.MatchString(request.LeaseID) ||
		request.Generation < 1 || !bundleDigest.MatchString(request.AuthorityDigest) || client == nil || install == nil {
		return "", ErrExecutionAuthority
	}
	result, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(request.SecretARN), VersionId: aws.String(request.VersionID),
	})
	if err != nil || result == nil || aws.ToString(result.ARN) != request.SecretARN ||
		aws.ToString(result.VersionId) != request.VersionID || result.SecretString == nil || len(*result.SecretString) > 4096 {
		return "", ErrExecutionAuthority
	}
	var envelope authorityEnvelope
	decode := json.NewDecoder(strings.NewReader(*result.SecretString))
	decode.DisallowUnknownFields()
	if decode.Decode(&envelope) != nil || decode.Decode(new(any)) != io.EOF ||
		envelope.AuthorityDelivery != request || envelope.Authority.InstanceID != instance.InstanceID ||
		!envelope.ExpiresAt.After(now) || envelope.ExpiresAt.After(now.Add(5*time.Minute)) {
		return "", ErrExecutionAuthority
	}
	digest := sha256.Sum256([]byte(envelope.Authority.Token))
	if hex.EncodeToString(digest[:]) != request.AuthorityDigest {
		return "", ErrExecutionAuthority
	}
	config, err := json.Marshal(envelope.Authority)
	if err != nil {
		return "", ErrExecutionAuthority
	}
	defer clear(config)
	installed, err := install(bytes.NewReader(config))
	if err != nil || installed != request.AuthorityDigest {
		return "", ErrExecutionAuthority
	}
	return installed, nil
}
