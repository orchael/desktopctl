package packer

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/orchael/desktopctl/internal/version"
)

// packerEnv returns os.Environ() with LANG and LC_ALL set to en_US.UTF-8 when
// absent. Packer's ansible provisioner runs "ansible-playbook --version" as a
// preflight check; Ansible requires a UTF-8 locale or it exits non-zero.
// It also maps GITHUB_NPM_TOKEN → PKR_VAR_github_npm_token so Packer can pass it
// to the Ansible provisioner as the npm registry auth token without requiring
// a separate variable to be set. GITHUB_NPM_TOKEN must have read:packages scope.
func packerEnv() []string {
	env := os.Environ()
	hasLang, hasLC, hasPKRToken := false, false, false
	for _, e := range env {
		switch {
		case strings.HasPrefix(e, "LANG="):
			hasLang = true
		case strings.HasPrefix(e, "LC_ALL="):
			hasLC = true
		case strings.HasPrefix(e, "PKR_VAR_github_npm_token="):
			hasPKRToken = true
		}
	}
	if !hasLang {
		env = append(env, "LANG=en_US.UTF-8")
	}
	if !hasLC {
		env = append(env, "LC_ALL=en_US.UTF-8")
	}
	if !hasPKRToken {
		if token := os.Getenv("GITHUB_NPM_TOKEN"); token != "" {
			env = append(env, "PKR_VAR_github_npm_token="+token)
		}
	}
	return env
}

// ManifestBuild represents a single build in the Packer manifest.
type ManifestBuild struct {
	ArtifactID    string            `json:"artifact_id"`
	BuilderType   string            `json:"builder_type"`
	Name          string            `json:"name"`
	Files         []ManifestFile    `json:"files"`
	PackerRunUUID string            `json:"packer_run_uuid"`
	BuildTime     int64             `json:"build_time"`
	CustomData    map[string]string `json:"custom_data"`
}

// ManifestFile represents a file in a manifest build.
type ManifestFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Manifest represents the structure of a Packer manifest.json file.
type Manifest struct {
	Builds      []ManifestBuild `json:"builds"`
	LastRunUUID string          `json:"last_run_uuid"`
}

// ParseManifest reads and parses a Packer manifest.json file.
func ParseManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	return &m, nil
}

// RegionAMIs extracts a region→AMI map from the last run in the manifest.
// artifact_id format: "region:ami-id" (single region) or "region1:ami-x,region2:ami-y" (multi-region).
// Only builds matching last_run_uuid are included so stale entries from prior builds are ignored.
func RegionAMIs(m *Manifest) map[string]string {
	result := make(map[string]string)
	for _, build := range m.Builds {
		if build.ArtifactID == "" || build.PackerRunUUID != m.LastRunUUID {
			continue
		}
		for pair := range strings.SplitSeq(build.ArtifactID, ",") {
			parts := strings.SplitN(strings.TrimSpace(pair), ":", 2)
			if len(parts) == 2 {
				region, amiID := parts[0], parts[1]
				result[region] = amiID
			}
		}
	}
	return result
}

// ValidateExecutionCandidate checks the manifest from the current Packer run.
func ValidateExecutionCandidate(manifest *Manifest, candidate ExecutionCandidate) error {
	valid := false
	for _, build := range manifest.Builds {
		if build.PackerRunUUID != manifest.LastRunUUID || build.ArtifactID == "" {
			continue
		}
		if build.CustomData["execution_profile"] != "execution-v1" ||
			build.CustomData["execution_binary_sha256"] != candidate.SHA256 ||
			build.CustomData["execution_binary_revision"] != candidate.Revision ||
			build.CustomData["execution_bridge_package_sha256"] != candidate.Bridge.PackageSHA ||
			build.CustomData["execution_bridge_binary_sha256"] != candidate.Bridge.BinarySHA ||
			build.CustomData["execution_bridge_revision"] != candidate.Bridge.Revision ||
			build.CustomData["bridge_version"] != candidate.Bridge.Version {
			return fmt.Errorf("execution-v1 AMI manifest does not match the reviewed binary")
		}
		if candidate.Web.Package != "" &&
			(build.CustomData["execution_web_package_sha256"] != candidate.Web.PackageSHA ||
				build.CustomData["execution_web_lockfile_sha256"] != candidate.Web.LockfileSHA ||
				build.CustomData["execution_web_revision"] != candidate.Web.Revision) {
			return fmt.Errorf("execution-v1 AMI manifest does not match the reviewed desktop-web inputs")
		}
		valid = true
	}
	if !valid {
		return fmt.Errorf("execution-v1 AMI manifest is missing a current build")
	}
	return nil
}

// ParseVarsFile reads a .pkrvars.hcl file and returns a map of string values.
// Only simple string assignments of the form  key = "value"  are extracted;
// other HCL constructs are silently ignored.
func ParseVarsFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open vars file: %w", err)
	}
	defer f.Close()

	vars := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, rest, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v := strings.TrimSpace(rest)
		if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) {
			vars[k] = v[1 : len(v)-1]
		}
	}
	return vars, scanner.Err()
}

// Init runs packer init to download required plugins.
func Init(ctx context.Context, packerDir string, w io.Writer) error {
	cmd := exec.CommandContext(ctx, "packer", "init", ".")
	cmd.Dir = packerDir
	cmd.Env = packerEnv()
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.Stdin = nil

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("packer init failed: %w", err)
	}
	return nil
}

// ExecutionCandidate pins the isolated bootstrap binary supplied by the reviewed build.
type ExecutionCandidate struct {
	BinaryPath string
	SHA256     string
	Revision   string
	Bridge     ExecutionBridge
	Web        ExecutionWeb
}

// ExecutionBridge identifies a reviewed package and its installed executable.
type ExecutionBridge struct {
	Package, PackageSHA, BinarySHA, Revision, Version string
}

// ExecutionWeb identifies the reviewed locally packed application and runtime lockfile.
type ExecutionWeb struct {
	Package, PackageSHA   string
	Lockfile, LockfileSHA string
	Revision              string
}

// Run executes packer build in the given directory.
// baseAMI is always required; the caller must resolve it before invoking Run.
// awsProfile is passed to the Amazon builder so it uses the CLI-selected account.
// copyRegions receive copies of the primary region's completed AMI.
// cliVersion is the desktopctl CLI version baked into the AMI tag.
// desktopWebVersion is the @orchael/desktopctl npm package version to install.
// novncDesktopVersion is the version string extracted from the base novnc-desktop AMI name.
// subnetID is the subnet for the Packer build instance; pass "" to rely on the default VPC.
// public controls whether the built AMI has public launch permissions.
func Run(ctx context.Context, packerDir string, varsFile string, region string, awsProfile string, copyRegions []string, baseAMI string, cliVersion string, desktopWebVersion string, novncDesktopVersion string, subnetID string, public bool, w io.Writer, candidate ExecutionCandidate) error {
	major, err := version.Major(cliVersion)
	if err != nil {
		return err
	}
	args := []string{"build"}
	if varsFile != "" {
		args = append(args, "-var-file="+varsFile)
	}
	if region != "" {
		args = append(args, "-var", "aws_region="+region)
	}
	args = append(args, "-var", "aws_profile="+awsProfile)
	regionsJSON, err := json.Marshal(append([]string{}, copyRegions...))
	if err != nil {
		return fmt.Errorf("encode AMI copy regions: %w", err)
	}
	args = append(args, "-var", "ami_regions="+string(regionsJSON))
	// Always override source_ami via -var so the vars file value cannot
	// accidentally trigger a stale lookup.
	args = append(args, "-var", "source_ami="+baseAMI)
	args = append(args, "-var", "desktopctl_version="+cliVersion)
	args = append(args, "-var", "desktopctl_major="+major)
	args = append(args, "-var", "build_date="+time.Now().UTC().Format("20060102"))
	args = append(args, "-var", "desktop_web_version="+desktopWebVersion)
	args = append(args, "-var", "novnc_desktop_version="+novncDesktopVersion)
	if subnetID != "" {
		args = append(args, "-var", "subnet_id="+subnetID)
	}
	// Override the vars file even for private builds. The CLI publishes only
	// after it has verified shared metadata on every regional image.
	args = append(args, "-var", "ami_public="+strconv.FormatBool(public))
	// Override both variables even for standard builds so a vars file cannot
	// put an execution image on the ordinary active-AMI path.
	args = append(args, "-var", "execution_binary="+candidate.BinaryPath,
		"-var", "execution_binary_sha256="+candidate.SHA256,
		"-var", "execution_binary_revision="+candidate.Revision,
		"-var", "execution_bridge_package="+candidate.Bridge.Package,
		"-var", "execution_bridge_package_sha256="+candidate.Bridge.PackageSHA,
		"-var", "execution_bridge_binary_sha256="+candidate.Bridge.BinarySHA,
		"-var", "execution_bridge_revision="+candidate.Bridge.Revision,
		"-var", "execution_bridge_version="+candidate.Bridge.Version,
		"-var", "execution_web_package="+candidate.Web.Package,
		"-var", "execution_web_package_sha256="+candidate.Web.PackageSHA,
		"-var", "execution_web_lockfile="+candidate.Web.Lockfile,
		"-var", "execution_web_lockfile_sha256="+candidate.Web.LockfileSHA,
		"-var", "execution_web_revision="+candidate.Web.Revision)
	args = append(args, ".")

	cmd := exec.CommandContext(ctx, "packer", args...)
	cmd.Dir = packerDir
	cmd.Env = packerEnv()
	if candidate.Web.Package != "" {
		// Do not expose an inherited package credential to the local artifact build.
		filtered := cmd.Env[:0]
		for _, variable := range cmd.Env {
			if !strings.HasPrefix(variable, "GITHUB_NPM_TOKEN=") && !strings.HasPrefix(variable, "PKR_VAR_github_npm_token=") {
				filtered = append(filtered, variable)
			}
		}
		cmd.Env = filtered
	}

	logPath := PackerBuildLogPath(packerDir, region, time.Now().UTC())
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		return fmt.Errorf("create packer log dir: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("create packer log %s: %w", logPath, err)
	}
	defer logFile.Close()

	_, _ = fmt.Fprintf(w, "Packer build log: %s\n", logPath)
	out := io.MultiWriter(w, logFile)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Stdin = nil

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("packer build failed: %w", err)
	}
	return nil
}

// PackerBuildLogPath returns the per-run log file used to persist Packer and
// Ansible output, including profile_tasks timing summaries.
func PackerBuildLogPath(packerDir, region string, t time.Time) string {
	safeRegion := strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(region)
	if safeRegion == "" {
		safeRegion = "default"
	}
	name := fmt.Sprintf("packer-%s-%s.log", safeRegion, t.UTC().Format("20060102-150405"))
	return filepath.Join(packerDir, "build-logs", name)
}
