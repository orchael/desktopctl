package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/orchael/desktopctl/internal/awsx"
)

var executionCreateUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var executionCreateAMI = regexp.MustCompile(`^ami-[0-9a-f]{8}([0-9a-f]{9})?$`)
var executionCreateSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)
var executionCreateAccount = regexp.MustCompile(`^[0-9]{12}$`)
var executionCreateDesktop = regexp.MustCompile(`^d-[0-9a-f]{8}$`)
var executionCreateAMIName = regexp.MustCompile(`^desktopctl-execution-v1-[0-9]{8}-[0-9]+$`)

type executionCreateBinding struct {
	TenantID       string `json:"tenantId"`
	LeaseID        string `json:"leaseId"`
	WorkspaceID    string `json:"workspaceId"`
	ProvisionRunID string `json:"provisionRunId"`
	ProfileID      string `json:"profileId"`
	Generation     int32  `json:"generation"`
	ImageID        string `json:"imageId"`
	ImageOwner     string `json:"imageOwner"`
	BinarySHA      string `json:"binarySha256"`
	BridgeVersion  string `json:"bridgeVersion"`
	Repository     string `json:"repository"`
	BaseRevision   string `json:"baseRevision"`
	InstanceType   string `json:"instanceType"`
}

func parseExecutionCreateBinding(raw, org, env, ami, owner, desktopID, instanceType string) (executionCreateBinding, error) {
	var b executionCreateBinding
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) > 4096 || decoder.Decode(&b) != nil || decoder.Decode(new(any)) != io.EOF {
		return b, errExecutionLauncherUnavailable
	}
	repoOwner, name, hasRepo := strings.Cut(b.Repository, "/")
	if !executionCreateUUID.MatchString(org) || b.TenantID != org ||
		env != "orgdev"+strings.ReplaceAll(org, "-", "")[:12] ||
		!executionCreateUUID.MatchString(b.LeaseID) || !executionCreateUUID.MatchString(b.WorkspaceID) ||
		b.LeaseID == b.WorkspaceID || !executionCreateUUID.MatchString(b.ProvisionRunID) || !executionCreateUUID.MatchString(b.ProfileID) ||
		b.Generation < 1 || b.ImageID != ami || !executionCreateAMI.MatchString(ami) ||
		!executionCreateAccount.MatchString(b.ImageOwner) || !executionCreateSHA.MatchString(b.BinarySHA) ||
		!executionDebVersion.MatchString(b.BridgeVersion) ||
		!hasRepo || repoOwner != owner || !executionRepoName.MatchString(name) || name == "." || name == ".." ||
		!executionBaseRevision.MatchString(b.BaseRevision) || !executionCreateDesktop.MatchString(desktopID) ||
		instanceType == "" || b.InstanceType != instanceType {
		return b, errExecutionLauncherUnavailable
	}
	return b, nil
}

var executionRepoName = regexp.MustCompile(`^[a-z0-9_.-]{1,100}$`)
var executionBaseRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (b executionCreateBinding) verifyAMI(info *awsx.AMIInfo) error {
	if info == nil || info.ID != b.ImageID || info.OwnerID != b.ImageOwner ||
		info.Public || info.State != "available" || info.Architecture != "x86_64" || info.IMDSSupport != "v2.0" ||
		!executionCreateAMIName.MatchString(info.Name) || info.Tags["ExecutionProfile"] != executionBootstrapProfile ||
		info.Tags["ExecutionCapability"] != "bootstrap-preview-v1" || info.Tags["ExecutionBinarySHA256"] != b.BinarySHA ||
		info.Tags["BridgeVersion"] != b.BridgeVersion {
		return errors.New("execution candidate AMI does not match the reviewed private image")
	}
	return nil
}

func (b executionCreateBinding) tagConfig(stack map[string]string) {
	stack["executionTenant"] = b.TenantID
	stack["executionLease"] = b.LeaseID
	stack["executionGeneration"] = strconv.FormatInt(int64(b.Generation), 10)
	stack["executionWorkspace"] = b.WorkspaceID
	stack["executionProvisionRun"] = b.ProvisionRunID
	stack["executionProfile"] = b.ProfileID
}

var executionSecretSuffix = regexp.MustCompile(`^[A-Za-z0-9]{6}$`)
