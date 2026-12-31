package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/config"
	"github.com/orchael/desktopctl/internal/packer"
	"github.com/orchael/desktopctl/internal/store"
	"github.com/orchael/desktopctl/internal/version"
	"github.com/spf13/cobra"
)

const novncAMIOwner = "819363892004"

var (
	amiRegions                 string
	amiVarsFile                string
	amiPackerDir               string
	amiBaseAMI                 string
	amiSubnetID                string
	amiPublic                  bool
	amiExecutionBinary         string
	amiExecutionDesktopSHA     string
	amiExecutionDesktopRev     string
	amiExecutionBridge         string
	amiExecutionBridgeSHA      string
	amiExecutionBridgeBinSHA   string
	amiExecutionBridgeRev      string
	amiExecutionBridgeVersion  string
	amiExecutionWebPackage     string
	amiExecutionWebLockfile    string
	amiExecutionWebPackageSHA  string
	amiExecutionWebLockfileSHA string
	amiExecutionWebRevision    string
)

var amiBuildCmd = &cobra.Command{
	Use:   "build",
	Short: "Build pre-baked AMIs using Packer",
	Long:  `Build a pre-baked AMI in the first specified region and copy it to the remaining regions. Public builds print the resulting AMI IDs without requiring a desktopctl foundation; an explicit --config also receives active AMI pins. Private builds store AMI history and update config.`,
	RunE:  runAmiBuild,
}

func init() {
	amiBuildCmd.Flags().StringVar(&amiRegions, "regions", "", "comma-separated AWS regions; build in the first and copy to the rest (defaults to configured region)")
	amiBuildCmd.Flags().StringVar(&amiVarsFile, "vars-file", "variables.pkrvars.hcl", "path to Packer variables file (relative to --packer-dir)")
	amiBuildCmd.Flags().StringVar(&amiPackerDir, "packer-dir", "packer", "path to Packer configuration directory")
	amiBuildCmd.Flags().StringVar(&amiBaseAMI, "base-ami", "", "explicit source AMI ID in the first build region (skips noVNC AMI lookup)")
	amiBuildCmd.Flags().StringVar(&amiSubnetID, "subnet-id", "", "subnet for the build instance in the first region (defaults to a foundation subnet or default VPC)")
	amiBuildCmd.Flags().BoolVar(&amiPublic, "public", false, "make the built AMI publicly accessible")
	amiBuildCmd.Flags().StringVar(&amiExecutionBinary, "execution-v1-binary", "", "reviewed Linux amd64 desktopctl binary for a private execution-v1 AMI candidate")
	amiBuildCmd.Flags().StringVar(&amiExecutionWebPackage, "execution-web-package", "", "local pnpm pack tarball for the private execution-v1 candidate")
	amiBuildCmd.Flags().StringVar(&amiExecutionWebLockfile, "execution-web-lockfile", "", "matching reviewed desktop-web pnpm lockfile")
	amiBuildCmd.Flags().StringVar(&amiExecutionWebPackageSHA, "execution-web-package-sha256", "", "reviewed desktop-web tarball SHA-256")
	amiBuildCmd.Flags().StringVar(&amiExecutionWebLockfileSHA, "execution-web-lockfile-sha256", "", "reviewed desktop-web lockfile SHA-256")
	amiBuildCmd.Flags().StringVar(&amiExecutionWebRevision, "execution-web-revision", "", "reviewed desktopctl source commit for the web package and lockfile")
	amiBuildCmd.Flags().StringVar(&amiExecutionDesktopSHA, "execution-v1-binary-sha256", "", "reviewed desktopctl binary SHA-256")
	amiBuildCmd.Flags().StringVar(&amiExecutionDesktopRev, "execution-v1-binary-revision", "", "reviewed desktopctl Git revision")
	amiBuildCmd.Flags().StringVar(&amiExecutionBridge, "execution-bridge-package", "", "reviewed local amd64 bridgectl Debian package")
	amiBuildCmd.Flags().StringVar(&amiExecutionBridgeSHA, "execution-bridge-package-sha256", "", "reviewed bridgectl Debian package SHA-256")
	amiBuildCmd.Flags().StringVar(&amiExecutionBridgeBinSHA, "execution-bridge-binary-sha256", "", "reviewed installed bridgectl binary SHA-256")
	amiBuildCmd.Flags().StringVar(&amiExecutionBridgeRev, "execution-bridge-revision", "", "reviewed bridgectl Git revision")
	amiBuildCmd.Flags().StringVar(&amiExecutionBridgeVersion, "execution-bridge-version", "", "reviewed bridgectl Debian package version")
	amiCmd.AddCommand(amiBuildCmd)
}

func runAmiBuild(cmd *cobra.Command, args []string) error {
	candidate, err := prepareExecutionCandidate(amiExecutionBinary, amiPublic)
	if err != nil {
		return err
	}
	if candidate.BinaryPath != "" && strings.TrimSpace(amiBaseAMI) == "" {
		return fmt.Errorf("execution-v1 candidate requires --base-ami with the reviewed source AMI ID")
	}
	if err := prepareExecutionHostPins(&candidate, amiExecutionDesktopSHA, amiExecutionDesktopRev, packer.ExecutionBridge{
		Package: amiExecutionBridge, PackageSHA: amiExecutionBridgeSHA, BinarySHA: amiExecutionBridgeBinSHA,
		Revision: amiExecutionBridgeRev, Version: amiExecutionBridgeVersion,
	}); err != nil {
		return err
	}
	candidate.Web, err = prepareExecutionWeb(candidate.BinaryPath != "", packer.ExecutionWeb{
		Package: amiExecutionWebPackage, Lockfile: amiExecutionWebLockfile,
		PackageSHA: amiExecutionWebPackageSHA, LockfileSHA: amiExecutionWebLockfileSHA,
		Revision: amiExecutionWebRevision,
	})
	if err != nil {
		return err
	}
	if candidate.Web.Package != "" && candidate.Web.Revision != candidate.Revision {
		return fmt.Errorf("desktop-web and desktopctl execution binary must pin the same source revision")
	}
	if err := requireTools("packer"); err != nil {
		return err
	}
	ctx := context.Background()
	if candidate.Web.Package == "" && os.Getenv("GITHUB_NPM_TOKEN") == "" {
		if candidate.BinaryPath != "" {
			return fmt.Errorf("set the protected build-only GITHUB_NPM_TOKEN for an execution-v1 candidate")
		}

		if cfg.GitHub.GitHubSecret == "" {
			return fmt.Errorf("run desktopctl setup or set GITHUB_NPM_TOKEN with read:packages scope before building an AMI")
		}
		awsCfg, err := awsx.LoadConfig(ctx, cfg.AWS.Region, cfg.AWS.Profile)
		if err != nil {
			return fmt.Errorf("load AWS config for GitHub Packages token: %w", err)
		}
		values, err := fetchSecretMap(ctx, awsCfg, cfg.GitHub.GitHubSecret)
		if err != nil {
			return fmt.Errorf("read setup GitHub secret: %w", err)
		}
		token := values["github_token"]
		if token == "" {
			return fmt.Errorf("GitHub secret %q has no github_token; run desktopctl setup or set GITHUB_NPM_TOKEN with read:packages scope", cfg.GitHub.GitHubSecret)
		}
		if err := os.Setenv("GITHUB_NPM_TOKEN", token); err != nil {
			return fmt.Errorf("set Packer token environment: %w", err)
		}
		defer os.Unsetenv("GITHUB_NPM_TOKEN")
		fmt.Fprintf(os.Stderr, "Using GitHub Packages token from setup secret %s\n", cfg.GitHub.GitHubSecret)
	}

	regions, err := parseAMIRegions(amiRegions, cfg.AWS.Region)
	if err != nil {
		return err
	}
	if amiPublic {
		for _, region := range regions {
			if err := checkPublicAMISharing(ctx, region); err != nil {
				return err
			}
		}
	}
	amiStore, err := openBuildAMIStore(ctx, amiPublic || candidate.BinaryPath != "")
	if err != nil {
		return err
	}

	// Run Packer
	absPackerDir, err := filepath.Abs(amiPackerDir)
	if err != nil {
		return fmt.Errorf("resolve packer dir: %w", err)
	}

	absVarsFile := amiVarsFile
	if !filepath.IsAbs(absVarsFile) {
		absVarsFile = filepath.Join(absPackerDir, amiVarsFile)
	}

	// Check that vars file exists
	if _, err := os.Stat(absVarsFile); err != nil {
		return fmt.Errorf("vars file not found: %w", err)
	}

	// Initialize Packer to download required plugins
	fmt.Fprintf(os.Stderr, "Initializing Packer plugins...\n")
	if err := packer.Init(ctx, absPackerDir, os.Stderr); err != nil {
		return fmt.Errorf("packer init failed: %w", err)
	}

	primaryRegion := regions[0]
	amiIDs, novncVersion, err := buildAMIForRegions(ctx, absPackerDir, absVarsFile, regions, candidate)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Built in %s and copied to %d additional region(s)\n", primaryRegion, len(regions)-1)
	if candidate.BinaryPath != "" {
		for _, region := range regions {
			fmt.Fprintf(os.Stdout, "%s: %s (private execution-v1 candidate, binary sha256 %s)\n",
				region, amiIDs[region], candidate.SHA256)
		}
		return nil
	}
	// Public publisher builds do not need a desktopctl foundation or AMI store.
	if amiPublic {
		return finishAMIBuild(ctx, regions, amiIDs, novncVersion, true, nil, cfg, cfgFile, os.Stdout)
	}
	// Private builds retain the existing AMI history and active config pins.
	configPath := cfgFile
	if configPath == "" {
		var err error
		configPath, err = config.DefaultPath()
		if err != nil {
			return err
		}
	}

	return finishAMIBuild(ctx, regions, amiIDs, novncVersion, false, amiStore, cfg, configPath, os.Stderr)
}

func prepareExecutionCandidate(path string, public bool) (packer.ExecutionCandidate, error) {
	if path == "" {
		return packer.ExecutionCandidate{}, nil
	}
	if public {
		return packer.ExecutionCandidate{}, fmt.Errorf("execution-v1 candidates must remain private")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return packer.ExecutionCandidate{}, err
	}
	file, err := os.Open(absolute)
	if err != nil {
		return packer.ExecutionCandidate{}, fmt.Errorf("open execution-v1 binary: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return packer.ExecutionCandidate{}, fmt.Errorf("execution-v1 binary must be a nonempty regular file")
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return packer.ExecutionCandidate{}, fmt.Errorf("hash execution-v1 binary: %w", err)
	}
	return packer.ExecutionCandidate{BinaryPath: absolute, SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
}

func openBuildAMIStore(ctx context.Context, public bool) (store.AMIStore, error) {
	if public {
		return nil, nil
	}
	if err := preflightAMIStore(ctx); err != nil {
		return nil, err
	}
	amiStore, err := openAMIStore(ctx)
	if err != nil {
		return nil, fmt.Errorf("open AMI store: %w", err)
	}
	return amiStore, nil
}

func finishAMIBuild(ctx context.Context, regions []string, amiIDs map[string]string, novncVersion string, public bool, amiStore store.AMIStore, buildCfg *config.Config, configPath string, out io.Writer) error {
	if public {
		for _, region := range regions {
			fmt.Fprintf(out, "%s: %s (public)\n", region, amiIDs[region])
		}
		if configPath != "" {
			if buildCfg.Desktop.ActiveAMI == nil {
				buildCfg.Desktop.ActiveAMI = make(map[string]string)
			}
			for _, region := range regions {
				buildCfg.Desktop.ActiveAMI[region] = amiIDs[region]
			}
			if err := buildCfg.Save(configPath); err != nil {
				return fmt.Errorf("save public AMI pins to config: %w", err)
			}
			fmt.Fprintln(out, "Active AMI pins saved to config")
		}
		return nil
	}
	if buildCfg.Desktop.ActiveAMI == nil {
		buildCfg.Desktop.ActiveAMI = make(map[string]string)
	}
	for _, region := range regions {
		amiID := amiIDs[region]
		record := &store.AMIRecord{Region: region, AMIID: amiID, NovncVersion: novncVersion}
		if err := amiStore.SaveAMI(ctx, record); err != nil {
			return fmt.Errorf("save AMI to store: %w", err)
		}
		buildCfg.Desktop.ActiveAMI[region] = amiID
		fmt.Fprintf(out, "  %s: %s (active)\n", region, amiID)
	}
	if err := buildCfg.Save(configPath); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Fprintln(out, "Config and AMI history saved")
	return nil
}

func checkPublicAMISharing(ctx context.Context, region string) error {
	awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
	if err != nil {
		return fmt.Errorf("load AWS config for AMI public access check in %s: %w", region, err)
	}
	out, err := ec2.NewFromConfig(awsCfg).GetImageBlockPublicAccessState(ctx, &ec2.GetImageBlockPublicAccessStateInput{})
	if err != nil {
		return fmt.Errorf("check AMI block public access in %s before building: %w", region, err)
	}
	return requirePublicAMISharing(region, aws.ToString(out.ImageBlockPublicAccessState), string(out.ManagedBy))
}

func requirePublicAMISharing(region, state, managedBy string) error {
	if state == "unblocked" {
		return nil
	}
	if state == "block-new-sharing" {
		return fmt.Errorf("public AMI build in %s cannot proceed: AMI Block Public Access is enabled (managed by %s); review the regional account setting before publishing", region, managedBy)
	}
	return fmt.Errorf("public AMI build in %s cannot proceed: unexpected AMI Block Public Access state %q (managed by %s)", region, state, managedBy)
}

func preflightAMIStore(ctx context.Context) error {
	if cfg.Fleet.AMITableName == "" {
		return nil
	}
	awsCfg, err := awsx.LoadConfig(ctx, cfg.AWS.Region, cfg.AWS.Profile)
	if err != nil {
		return fmt.Errorf("AWS config for AMI store preflight: %w", err)
	}
	exists, err := awsx.DynamoTableExists(ctx, awsCfg, cfg.Fleet.AMITableName)
	if err != nil {
		return fmt.Errorf("check AMI history table %q in AWS control region %s: %w", cfg.Fleet.AMITableName, cfg.AWS.Region, err)
	}
	if !exists {
		return missingAMITableError(cfg.Fleet.AMITableName, cfg.AWS.Region, cfg.Fleet.Environment)
	}
	return nil
}

func missingAMITableError(tableName, region, environment string) error {
	return fmt.Errorf("AMI history table %q does not exist in AWS control region %s; run `desktopctl init-foundation` for environment %q or set fleet.ami_table_name to the existing AMI history table", tableName, region, environment)
}

func parseAMIRegions(raw, fallback string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		raw = fallback
	}
	seen := make(map[string]bool)
	var regions []string
	for _, value := range strings.Split(raw, ",") {
		region := strings.TrimSpace(value)
		if region == "" || seen[region] {
			continue
		}
		seen[region] = true
		regions = append(regions, region)
	}
	if len(regions) == 0 {
		return nil, fmt.Errorf("AWS region is required: set aws.region in config or pass --regions")
	}
	return regions, nil
}

const novncAMINamePrefix = "novnc-desktop-ubuntu-24.04-elementary-"

var novncAMINamePattern = regexp.MustCompile(`^novnc-desktop-ubuntu-(?:22\.04|24\.04)(?:-[a-z0-9]+)*-elementary-(\d{8}-\d{6})$`)

// novncVersionFromAMIName extracts the version stamp from a novnc-desktop AMI
// name (e.g. "novnc-desktop-ubuntu-24.04-elementary-20260525-005909" →
// "20260525-005909"). Returns an empty string when the name doesn't match.
func novncVersionFromAMIName(name string) string {
	match := novncAMINamePattern.FindStringSubmatch(name)
	if len(match) != 2 {
		return ""
	}
	return match[1]
}

func buildAMIForRegions(ctx context.Context, packerDir, varsFile string, regions []string, candidate packer.ExecutionCandidate) (map[string]string, string, error) {
	region := regions[0]
	fmt.Fprintf(os.Stderr, "Building AMI in %s; copying to %v\n", region, regions[1:])

	// Resolve source_ami in the primary region; any vars-file value is ignored.
	baseAMI := amiBaseAMI
	awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
	if err != nil {
		return nil, "", fmt.Errorf("load AWS config for %s: %w", region, err)
	}

	if baseAMI == "" {
		namePattern := novncAMINamePrefix + "*"
		fmt.Fprintf(os.Stderr, "Looking up novnc-desktop AMI (%s) in %s...\n", namePattern, region)
		baseAMI, err = awsx.FindLatestAMI(ctx, awsCfg, namePattern, novncAMIOwner)
		if err != nil {
			return nil, "", fmt.Errorf("find novnc-desktop AMI in %s: %w", region, err)
		}
		fmt.Fprintf(os.Stderr, "Resolved novnc-desktop base AMI: %s\n", baseAMI)
	} else {
		fmt.Fprintf(os.Stderr, "Using explicit base AMI: %s\n", baseAMI)
	}

	info, err := awsx.DescribeAMI(ctx, awsCfg, baseAMI)
	if err != nil {
		return nil, "", fmt.Errorf("describe base AMI %s: %w", baseAMI, err)
	}
	if candidate.BinaryPath != "" && (info.ID != baseAMI || info.OwnerID != novncAMIOwner ||
		info.State != "available" || !info.Public || info.Architecture != "x86_64") {
		return nil, "", fmt.Errorf("reviewed base AMI %s is not an available public x86_64 image from the noVNC publisher", baseAMI)
	}
	fmt.Fprintf(os.Stderr, "Base AMI name:        %s\n", info.Name)
	fmt.Fprintf(os.Stderr, "Base AMI description: %s\n", info.Description)
	fmt.Fprintf(os.Stderr, "Base AMI created:     %s\n", info.CreatedAt)
	novncDesktopVersion := novncVersionFromAMIName(info.Name)
	if novncDesktopVersion == "" {
		return nil, "", fmt.Errorf("could not extract novnc-desktop version from base AMI name %q (expected Ubuntu 22.04 or 24.04 elementary noVNC AMI name)", info.Name)
	}
	fmt.Fprintf(os.Stderr, "novnc-desktop version: %s\n", novncDesktopVersion)

	subnetID := amiSubnetID
	if subnetID == "" {
		subnetID, err = awsx.FindSubnetByTag(ctx, awsCfg, cfg.Fleet.Environment)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: subnet lookup failed for %s: %v; Packer will rely on the default VPC\n", region, err)
			subnetID = ""
		}
	}
	if subnetID != "" {
		fmt.Fprintf(os.Stderr, "Packer build subnet: %s\n", subnetID)
	}

	// Keep all regional copies private until their shared metadata is visible.
	if err := packer.Run(ctx, packerDir, varsFile, region, cfg.AWS.Profile, regions[1:], baseAMI, version.Version, version.DesktopWebVersion, novncDesktopVersion, subnetID, false, os.Stderr, candidate); err != nil {
		return nil, "", fmt.Errorf("packer build in %s: %w", region, err)
	}
	manifest, err := packer.ParseManifest(filepath.Join(packerDir, "manifest.json"))
	if err != nil {
		return nil, "", fmt.Errorf("parse manifest for %s: %w", region, err)
	}
	if candidate.BinaryPath != "" {
		if err := packer.ValidateExecutionCandidate(manifest, candidate); err != nil {
			return nil, "", err
		}
	}
	amiIDs, err := selectedRegionAMIs(packer.RegionAMIs(manifest), regions)
	if err != nil {
		return nil, "", err
	}
	if err := finalizeAMIVisibility(ctx, regions, amiIDs, amiPublic, publishSharedAMIMetadata, publishPublicAMIs); err != nil {
		return nil, "", err
	}
	return amiIDs, novncDesktopVersion, nil
}

func finalizeAMIVisibility(ctx context.Context, regions []string, amiIDs map[string]string, public bool,
	tag, publish func(context.Context, []string, map[string]string) error) error {
	if err := tag(ctx, regions, amiIDs); err != nil {
		return err
	}
	if public {
		return publish(ctx, regions, amiIDs)
	}
	return nil
}

// Packer applies its tags to both AMIs and snapshots, but ec2:SharedTag/ keys
// are valid only on AMIs. Publish them after the build and copies finish, before
// the image IDs are recorded or activated.
func publishSharedAMIMetadata(ctx context.Context, regions []string, amiIDs map[string]string) error {
	for _, region := range regions {
		amiID := amiIDs[region]
		awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
		if err != nil {
			return fmt.Errorf("load AWS config to tag AMI %s in %s: %w", amiID, region, err)
		}
		info, err := awsx.DescribeAMI(ctx, awsCfg, amiID)
		if err != nil {
			return fmt.Errorf("describe built AMI %s in %s: %w", amiID, region, err)
		}
		input, err := sharedAMITagInput(amiID, info)
		if err != nil {
			return fmt.Errorf("prepare shared tags for AMI %s in %s: %w", amiID, region, err)
		}
		if _, err := ec2.NewFromConfig(awsCfg).CreateTags(ctx, input); err != nil {
			return fmt.Errorf("publish shared tags for AMI %s in %s: %w", amiID, region, err)
		}
		for attempt := 0; ; attempt++ {
			verified, verifyErr := awsx.DescribeAMI(ctx, awsCfg, amiID)
			if verifyErr == nil && verified.ID == amiID &&
				verified.Tags["ec2:SharedTag/BridgeVersion"] == info.Tags["BridgeVersion"] &&
				verified.Tags["ec2:SharedTag/ManagedProviderHelperSHA256"] == info.Tags["ManagedProviderHelperSHA256"] &&
				verified.Tags["ec2:SharedTag/HibernationVerified"] == "false" {
				break
			}
			if attempt == 4 {
				return fmt.Errorf("shared tags for AMI %s in %s are not visible after publication: %v", amiID, region, verifyErr)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

func publishPublicAMIs(ctx context.Context, regions []string, amiIDs map[string]string) error {
	for _, region := range regions {
		amiID := amiIDs[region]
		awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
		if err != nil {
			return fmt.Errorf("load AWS config to publish AMI %s in %s: %w", amiID, region, err)
		}
		_, err = ec2.NewFromConfig(awsCfg).ModifyImageAttribute(ctx, &ec2.ModifyImageAttributeInput{
			ImageId: aws.String(amiID),
			LaunchPermission: &ec2types.LaunchPermissionModifications{Add: []ec2types.LaunchPermission{
				{Group: ec2types.PermissionGroupAll},
			}},
		})
		if err != nil {
			return fmt.Errorf("publish AMI %s in %s after shared-tag verification: %w", amiID, region, err)
		}
	}
	return nil
}

func sharedAMITagInput(amiID string, info *awsx.AMIInfo) (*ec2.CreateTagsInput, error) {
	if info == nil || info.ID != amiID {
		return nil, fmt.Errorf("built AMI metadata does not match %s", amiID)
	}
	version := info.Tags["BridgeVersion"]
	if version == "" {
		return nil, fmt.Errorf("built AMI has no BridgeVersion tag")
	}
	if info.Tags["HibernationVerified"] != "false" {
		return nil, fmt.Errorf("built AMI must start with HibernationVerified=false")
	}
	helperSHA := info.Tags["ManagedProviderHelperSHA256"]
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(helperSHA) {
		return nil, fmt.Errorf("built AMI has no valid ManagedProviderHelperSHA256 tag")
	}
	return &ec2.CreateTagsInput{
		Resources: []string{amiID},
		Tags: []ec2types.Tag{
			{Key: aws.String("ec2:SharedTag/BridgeVersion"), Value: aws.String(version)},
			{Key: aws.String("ec2:SharedTag/ManagedProviderHelperSHA256"), Value: aws.String(helperSHA)},
			{Key: aws.String("ec2:SharedTag/HibernationVerified"), Value: aws.String("false")},
		},
	}, nil
}

func selectedRegionAMIs(manifestAMIs map[string]string, regions []string) (map[string]string, error) {
	selected := make(map[string]string, len(regions))
	for _, requestedRegion := range regions {
		if manifestAMIs[requestedRegion] == "" {
			return nil, fmt.Errorf("no AMI found in Packer manifest for %s", requestedRegion)
		}
		selected[requestedRegion] = manifestAMIs[requestedRegion]
	}
	return selected, nil
}
