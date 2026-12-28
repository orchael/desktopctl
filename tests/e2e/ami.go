package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/config"
	"github.com/orchael/desktopctl/internal/version"
)

var smokeAMIName = regexp.MustCompile(`^desktopctl-v[0-9]+-`)

// smokeCheckoutVersion treats an unavailable Git checkout as unversioned. A
// dirty checkout always exercises the newest AMI, regardless of its tag.
func smokeCheckoutVersion(ctx context.Context, execute executor) (string, string) {
	if _, err := version.Major(version.Version); err != nil {
		return "", "unversioned test checkout"
	}
	status, err := execute(ctx, "git", []string{"status", "--porcelain=v1", "--untracked-files=all"}, nil)
	if err != nil || len(strings.TrimSpace(string(status))) != 0 {
		return "", "dirty test checkout"
	}
	return version.Version, "test version " + version.Version
}

func smokeCLIVersion(ctx context.Context, execute executor, binary string) (string, error) {
	out, err := execute(ctx, binary, []string{"version"}, nil)
	if err != nil {
		return "", err
	}
	parts := strings.Fields(string(out))
	if len(parts) != 2 || parts[0] != "desktopctl" {
		return "", fmt.Errorf("unexpected desktopctl version output")
	}
	if _, err := version.Major(parts[1]); err != nil {
		return "", fmt.Errorf("invalid desktopctl version output: %w", err)
	}
	return parts[1], nil
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

func smokeCheckoutRevision(ctx context.Context, execute executor, releaseVersion string) (string, bool) {
	head, err := execute(ctx, "git", []string{"rev-parse", "HEAD"}, nil)
	if err != nil {
		return "", false
	}
	revision := strings.TrimSpace(string(head))
	if !commitID.MatchString(revision) {
		return "", false
	}
	tag, err := execute(ctx, "git", []string{"rev-parse", "v" + releaseVersion + "^{commit}"}, nil)
	return revision, err == nil && revision == strings.TrimSpace(string(tag))
}

func smokeCLIRevision(ctx context.Context, execute executor, binary string) (string, bool, error) {
	out, err := execute(ctx, "go", []string{"version", "-m", binary}, nil)
	if err != nil {
		return "", false, err
	}
	revision, modified := "", ""
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "build" {
			continue
		}
		if strings.HasPrefix(fields[1], "vcs.revision=") {
			revision = strings.TrimPrefix(fields[1], "vcs.revision=")
		}
		if strings.HasPrefix(fields[1], "vcs.modified=") {
			modified = strings.TrimPrefix(fields[1], "vcs.modified=")
		}
	}
	if !commitID.MatchString(revision) || (modified != "true" && modified != "false") {
		return "", false, errors.New("CLI has no valid Go VCS build metadata")
	}
	return revision, modified == "true", nil
}

// resolveSmokeAMI searches images owned by the current account and the
// configured publisher. It does not depend on the operator's active AMI pin.
func resolveSmokeAMI(ctx context.Context, region, profile, configPath, requestedVersion string) (string, error) {
	operator, err := config.LoadOrDefault(configPath)
	if err != nil {
		return "", err
	}
	awsCfg, err := awsx.LoadConfig(ctx, region, profile)
	if err != nil {
		return "", fmt.Errorf("load AWS config for smoke AMI discovery: %w", err)
	}
	owners := []string{"self"}
	if publisher := strings.TrimSpace(operator.Desktop.PublicAMIOwner); publisher != "" {
		owners = append(owners, publisher)
	}
	client := ec2.NewFromConfig(awsCfg)
	paginator := ec2.NewDescribeImagesPaginator(client, &ec2.DescribeImagesInput{
		Owners: owners,
		Filters: []ec2types.Filter{
			{Name: aws.String("name"), Values: []string{"desktopctl-v*"}},
			{Name: aws.String("state"), Values: []string{"available"}},
			{Name: aws.String("root-device-type"), Values: []string{"ebs"}},
			{Name: aws.String("virtualization-type"), Values: []string{"hvm"}},
			{Name: aws.String("architecture"), Values: []string{"x86_64"}},
		},
		MaxResults: aws.Int32(1000),
	})
	var images []ec2types.Image
	for page := 0; paginator.HasMorePages(); page++ {
		if page == 10 {
			return "", fmt.Errorf("smoke AMI discovery exceeded 10 pages in %s", region)
		}
		result, err := paginator.NextPage(ctx)
		if err != nil {
			return "", fmt.Errorf("list smoke AMIs in %s: %w", region, err)
		}
		images = append(images, result.Images...)
	}
	id, err := selectSmokeAMI(images, requestedVersion)
	if err != nil {
		return "", fmt.Errorf("select smoke AMI in %s (test version %q): %w", region, requestedVersion, err)
	}
	return id, nil
}

func selectSmokeAMI(images []ec2types.Image, requestedVersion string) (string, error) {
	var selected *ec2types.Image
	for i := range images {
		image := &images[i]
		if image.State != ec2types.ImageStateAvailable || image.Architecture != ec2types.ArchitectureValuesX8664 ||
			image.RootDeviceType != ec2types.DeviceTypeEbs || image.VirtualizationType != ec2types.VirtualizationTypeHvm ||
			!smokeAMIName.MatchString(aws.ToString(image.Name)) || aws.ToString(image.ImageId) == "" {
			continue
		}
		if requestedVersion != "" {
			tags := make(map[string]string, len(image.Tags))
			for _, tag := range image.Tags {
				tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
			}
			if awsx.AMIMetadataTag(&awsx.AMIInfo{Tags: tags}, "DesktopctlVersion") != requestedVersion {
				continue
			}
		}
		if selected == nil || aws.ToString(image.CreationDate) > aws.ToString(selected.CreationDate) ||
			aws.ToString(image.CreationDate) == aws.ToString(selected.CreationDate) && aws.ToString(image.ImageId) > aws.ToString(selected.ImageId) {
			selected = image
		}
	}
	if selected == nil {
		if requestedVersion != "" {
			return "", fmt.Errorf("no available desktopctl AMI has a visible DesktopctlVersion=%s tag; build or share a matching AMI", requestedVersion)
		}
		return "", fmt.Errorf("no available desktopctl AMI found")
	}
	return aws.ToString(selected.ImageId), nil
}
