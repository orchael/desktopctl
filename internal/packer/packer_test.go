package packer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseManifest_singleRegion(t *testing.T) {
	manifest := Manifest{
		Builds: []ManifestBuild{
			{
				ArtifactID:  "us-east-2:ami-0abc123456def7890",
				BuilderType: "amazon-ebs",
				Name:        "amazon-ebs.ubuntu",
			},
		},
	}

	// Write to temp file
	data, _ := json.Marshal(manifest)
	tmpfile, _ := os.CreateTemp("", "manifest.json")
	defer os.Remove(tmpfile.Name())
	tmpfile.Write(data)
	tmpfile.Close()

	// Parse
	parsed, err := ParseManifest(tmpfile.Name())
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}

	if len(parsed.Builds) != 1 {
		t.Fatalf("expected 1 build, got %d", len(parsed.Builds))
	}

	if parsed.Builds[0].ArtifactID != "us-east-2:ami-0abc123456def7890" {
		t.Errorf("artifact ID mismatch: %q", parsed.Builds[0].ArtifactID)
	}
}

func TestRegionAMIs_singleRegion(t *testing.T) {
	manifest := &Manifest{
		Builds: []ManifestBuild{
			{
				ArtifactID: "us-east-2:ami-0abc123456def7890",
			},
		},
	}

	result := RegionAMIs(manifest)
	if len(result) != 1 {
		t.Fatalf("expected 1 region, got %d", len(result))
	}

	if amiID, ok := result["us-east-2"]; !ok {
		t.Error("us-east-2 not found in result")
	} else if amiID != "ami-0abc123456def7890" {
		t.Errorf("AMI ID mismatch: expected ami-0abc123456def7890, got %q", amiID)
	}
}

func TestRegionAMIs_multiRegion(t *testing.T) {
	manifest := &Manifest{
		Builds: []ManifestBuild{
			{
				ArtifactID: "us-east-1:ami-xxxx,us-west-2:ami-yyyy",
			},
		},
	}

	result := RegionAMIs(manifest)
	if len(result) != 2 {
		t.Fatalf("expected 2 regions, got %d", len(result))
	}

	tests := map[string]string{
		"us-east-1": "ami-xxxx",
		"us-west-2": "ami-yyyy",
	}

	for region, expected := range tests {
		if amiID, ok := result[region]; !ok {
			t.Errorf("%s not found in result", region)
		} else if amiID != expected {
			t.Errorf("AMI ID mismatch for %s: expected %q, got %q", region, expected, amiID)
		}
	}
}

func TestRegionAMIs_empty(t *testing.T) {
	manifest := &Manifest{Builds: []ManifestBuild{}}
	result := RegionAMIs(manifest)
	if len(result) != 0 {
		t.Errorf("expected empty map, got %d regions", len(result))
	}
}

func TestParseManifest_invalidJSON(t *testing.T) {
	tmpfile, _ := os.CreateTemp("", "manifest.json")
	defer os.Remove(tmpfile.Name())
	tmpfile.WriteString("{ invalid json")
	tmpfile.Close()

	_, err := ParseManifest(tmpfile.Name())
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestParseManifest_fileNotFound(t *testing.T) {
	_, err := ParseManifest(filepath.Join(os.TempDir(), "nonexistent-manifest.json"))
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestRegionAMIs_UUIDFilter_OnlyMatchingBuildReturned(t *testing.T) {
	const lastUUID = "uuid-last-run"
	const otherUUID = "uuid-old-run"

	manifest := &Manifest{
		LastRunUUID: lastUUID,
		Builds: []ManifestBuild{
			{
				ArtifactID:    "us-east-1:ami-new",
				PackerRunUUID: lastUUID,
			},
			{
				ArtifactID:    "us-east-1:ami-old",
				PackerRunUUID: otherUUID,
			},
		},
	}

	result := RegionAMIs(manifest)
	if len(result) != 1 {
		t.Fatalf("expected 1 region, got %d", len(result))
	}
	amiID, ok := result["us-east-1"]
	if !ok {
		t.Fatal("us-east-1 not found in result")
	}
	if amiID != "ami-new" {
		t.Errorf("expected ami-new (from last run), got %q", amiID)
	}
}

func TestRegionAMIs_UUIDFilter_NoBuildMatchesLastRunUUID(t *testing.T) {
	const lastUUID = "uuid-last-run"

	manifest := &Manifest{
		LastRunUUID: lastUUID,
		Builds: []ManifestBuild{
			{
				ArtifactID:    "us-east-1:ami-old",
				PackerRunUUID: "uuid-some-other-run",
			},
			{
				ArtifactID:    "us-west-2:ami-also-old",
				PackerRunUUID: "uuid-another-old-run",
			},
		},
	}

	result := RegionAMIs(manifest)
	if len(result) != 0 {
		t.Errorf("expected empty map when no build matches LastRunUUID, got %d entries", len(result))
	}
}

func TestRegionAMIs_UUIDFilter_EmptyArtifactIDSkipped(t *testing.T) {
	const lastUUID = "uuid-last-run"

	manifest := &Manifest{
		LastRunUUID: lastUUID,
		Builds: []ManifestBuild{
			{
				ArtifactID:    "",
				PackerRunUUID: lastUUID,
			},
		},
	}

	result := RegionAMIs(manifest)
	if len(result) != 0 {
		t.Errorf("expected empty map when ArtifactID is empty, got %d entries", len(result))
	}
}

// writeFakePacker creates a shell script named "packer" in dir that exits with exitCode.
func writeFakePacker(t *testing.T, dir string, exitCode int) {
	t.Helper()
	path := filepath.Join(dir, "packer")
	content := fmt.Sprintf("#!/bin/sh\nexit %d\n", exitCode)
	if err := os.WriteFile(path, []byte(content), 0755); err != nil {
		t.Fatalf("writeFakePacker: %v", err)
	}
}

func TestParseVarsFile_BasicParsing(t *testing.T) {
	f, err := os.CreateTemp("", "*.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString("aws_region = \"us-east-1\"\nsource_ami = \"ami-12345678\"\n")
	f.Close()

	vars, err := ParseVarsFile(f.Name())
	if err != nil {
		t.Fatalf("ParseVarsFile: %v", err)
	}
	if vars["aws_region"] != "us-east-1" {
		t.Errorf("aws_region: got %q", vars["aws_region"])
	}
	if vars["source_ami"] != "ami-12345678" {
		t.Errorf("source_ami: got %q", vars["source_ami"])
	}
}

func TestParseVarsFile_IgnoresCommentsAndBlanks(t *testing.T) {
	f, err := os.CreateTemp("", "*.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString("# this is a comment\n\nname = \"my-ami\"\n")
	f.Close()

	vars, err := ParseVarsFile(f.Name())
	if err != nil {
		t.Fatalf("ParseVarsFile: %v", err)
	}
	if len(vars) != 1 {
		t.Errorf("expected 1 var, got %d", len(vars))
	}
	if vars["name"] != "my-ami" {
		t.Errorf("name: got %q", vars["name"])
	}
}

func TestParseVarsFile_IgnoresNonStringValues(t *testing.T) {
	f, err := os.CreateTemp("", "*.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString("count = 3\nenabled = true\nname = \"ami\"\n")
	f.Close()

	vars, err := ParseVarsFile(f.Name())
	if err != nil {
		t.Fatalf("ParseVarsFile: %v", err)
	}
	if _, ok := vars["count"]; ok {
		t.Error("count should not be parsed (not a quoted string)")
	}
	if _, ok := vars["enabled"]; ok {
		t.Error("enabled should not be parsed (not a quoted string)")
	}
	if vars["name"] != "ami" {
		t.Errorf("name: got %q", vars["name"])
	}
}

func TestParseVarsFile_MissingFile(t *testing.T) {
	_, err := ParseVarsFile(filepath.Join(os.TempDir(), "nonexistent-vars.pkrvars.hcl"))
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestParseVarsFile_EmptyFile(t *testing.T) {
	f, err := os.CreateTemp("", "*.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.Close()

	vars, err := ParseVarsFile(f.Name())
	if err != nil {
		t.Fatalf("ParseVarsFile: %v", err)
	}
	if len(vars) != 0 {
		t.Errorf("expected empty map, got %d vars", len(vars))
	}
}

func TestParseVarsFile_IgnoresLineWithoutEquals(t *testing.T) {
	f, err := os.CreateTemp("", "*.pkrvars.hcl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString("justakeynovalue\nname = \"ok\"\n")
	f.Close()

	vars, err := ParseVarsFile(f.Name())
	if err != nil {
		t.Fatalf("ParseVarsFile: %v", err)
	}
	if _, ok := vars["justakeynovalue"]; ok {
		t.Error("line without '=' should be ignored")
	}
	if vars["name"] != "ok" {
		t.Errorf("name: got %q", vars["name"])
	}
}

func TestInit_Success(t *testing.T) {
	binDir := t.TempDir()
	writeFakePacker(t, binDir, 0)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var buf bytes.Buffer
	if err := Init(context.Background(), t.TempDir(), &buf); err != nil {
		t.Fatalf("Init: %v", err)
	}
}

func TestInit_Failure(t *testing.T) {
	binDir := t.TempDir()
	writeFakePacker(t, binDir, 1)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var buf bytes.Buffer
	err := Init(context.Background(), t.TempDir(), &buf)
	if err == nil {
		t.Fatal("expected error from Init")
	}
	if !strings.Contains(err.Error(), "packer init failed") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestRun_Success(t *testing.T) {
	binDir := t.TempDir()
	writeFakePacker(t, binDir, 0)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	workDir := t.TempDir()
	var buf bytes.Buffer
	if err := Run(context.Background(), workDir, "", "us-east-1", "", nil, "ami-base", "0.0.0", "0.0.0", "20260101-000000", "", false, &buf, ExecutionCandidate{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(buf.String(), filepath.Join(workDir, "build-logs", "packer-us-east-1-")) {
		t.Errorf("expected output to include packer build log path, got %q", buf.String())
	}
	logs, err := filepath.Glob(filepath.Join(workDir, "build-logs", "packer-us-east-1-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected one build log, got %d", len(logs))
	}
}

func TestRun_Failure(t *testing.T) {
	binDir := t.TempDir()
	writeFakePacker(t, binDir, 1)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var buf bytes.Buffer
	err := Run(context.Background(), t.TempDir(), "", "us-east-1", "", nil, "ami-base", "0.0.0", "0.0.0", "20260101-000000", "", false, &buf, ExecutionCandidate{})
	if err == nil {
		t.Fatal("expected error from Run")
	}
	if !strings.Contains(err.Error(), "packer build failed") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestRun_WithVarsFileAndPublic(t *testing.T) {
	binDir := t.TempDir()
	writeFakePacker(t, binDir, 0)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	workDir := t.TempDir()
	varsFile := filepath.Join(workDir, "test.pkrvars.hcl")
	if err := os.WriteFile(varsFile, []byte("name = \"test\"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Run(context.Background(), workDir, varsFile, "us-west-2", "", nil, "ami-base2", "0.0.0", "0.0.0", "20260101-000000", "", true, &buf, ExecutionCandidate{}); err != nil {
		t.Fatalf("Run with vars and public: %v", err)
	}
}

func TestRunPassesMajorAndUTCDate(t *testing.T) {
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "args")
	packerPath := filepath.Join(binDir, "packer")
	if err := os.WriteFile(packerPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PACKER_ARGS_FILE\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PACKER_ARGS_FILE", argsPath)
	var buf bytes.Buffer
	if err := Run(context.Background(), t.TempDir(), "", "ca-central-1", "marka", []string{"us-east-1", "us-west-2"}, "ami-base", "12.3.4", "12.3.4", "20260710-140357", "", true, &buf, ExecutionCandidate{}); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"desktopctl_major=12", "build_date=" + time.Now().UTC().Format("20060102"), "ami_public=true", `ami_regions=["us-east-1","us-west-2"]`, "aws_profile=marka"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("packer args missing %q: %s", want, args)
		}
	}
}

func TestRunPassesEmptyCopyRegions(t *testing.T) {
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "args")
	packerPath := filepath.Join(binDir, "packer")
	if err := os.WriteFile(packerPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PACKER_ARGS_FILE\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PACKER_ARGS_FILE", argsPath)
	var buf bytes.Buffer
	if err := Run(context.Background(), t.TempDir(), "", "ca-central-1", "", nil, "ami-base", "0.7.0", "0.7.0", "20260710-140357", "", false, &buf, ExecutionCandidate{}); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "ami_regions=[]") {
		t.Errorf("single-region build must pass an empty copy list: %s", args)
	}
	if !strings.Contains(string(args), "ami_public=false") {
		t.Errorf("private build must override a public vars-file setting: %s", args)
	}
}

func TestPackerBuildLogPath(t *testing.T) {
	got := PackerBuildLogPath("/tmp/packer", "us:east/1", time.Date(2026, 9, 2, 3, 4, 5, 0, time.UTC))
	want := filepath.Join("/tmp/packer", "build-logs", "packer-us-east-1-20260902-030405.log")
	if got != want {
		t.Errorf("PackerBuildLogPath() = %q, want %q", got, want)
	}
}

func TestExecutionCandidateManifestRejectsStaleOrMismatchedArtifacts(t *testing.T) {
	candidate := ExecutionCandidate{BinaryPath: "/tmp/approved-desktopctl", SHA256: strings.Repeat("a", 64)}
	manifest := &Manifest{LastRunUUID: "current", Builds: []ManifestBuild{{
		PackerRunUUID: "older", ArtifactID: "us-east-1:ami-stale",
		CustomData: map[string]string{"execution_profile": "execution-v1", "execution_binary_sha256": candidate.SHA256},
	}}}
	if err := ValidateExecutionCandidate(manifest, candidate); err == nil {
		t.Fatal("stale manifest accepted")
	}
	manifest.Builds[0].PackerRunUUID = "current"
	if err := ValidateExecutionCandidate(manifest, candidate); err != nil {
		t.Fatal(err)
	}
	manifest.Builds[0].CustomData["execution_binary_sha256"] = strings.Repeat("b", 64)
	if err := ValidateExecutionCandidate(manifest, candidate); err == nil {
		t.Fatal("substituted binary accepted")
	}
}

func TestExecutionManifestPinsBridgeAndDesktopctlBuildIdentity(t *testing.T) {
	candidate := ExecutionCandidate{
		BinaryPath: "/reviewed/desktopctl", SHA256: strings.Repeat("a", 64), Revision: strings.Repeat("b", 40),
		Bridge: ExecutionBridge{
			Package: "/reviewed/bridgectl.deb", PackageSHA: strings.Repeat("c", 64),
			BinarySHA: strings.Repeat("d", 64), Revision: strings.Repeat("e", 40), Version: "1.8.0+reviewed",
		},
	}
	data := map[string]string{
		"execution_profile": "execution-v1", "execution_binary_sha256": candidate.SHA256,
		"execution_binary_revision": candidate.Revision, "execution_bridge_package_sha256": candidate.Bridge.PackageSHA,
		"execution_bridge_binary_sha256": candidate.Bridge.BinarySHA, "execution_bridge_revision": candidate.Bridge.Revision,
		"bridge_version": candidate.Bridge.Version,
	}
	manifest := &Manifest{LastRunUUID: "run", Builds: []ManifestBuild{{PackerRunUUID: "run", ArtifactID: "us-east-1:ami-fixture", CustomData: data}}}
	if err := ValidateExecutionCandidate(manifest, candidate); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"execution_binary_revision", "execution_bridge_package_sha256", "execution_bridge_binary_sha256", "execution_bridge_revision", "bridge_version"} {
		t.Run(key, func(t *testing.T) {
			original := data[key]
			delete(data, key)
			if err := ValidateExecutionCandidate(manifest, candidate); err == nil {
				t.Fatal("missing immutable identity accepted")
			}
			data[key] = original
		})
	}
}

func TestExecutionWebManifestRequiresBothDigestsAndRevision(t *testing.T) {
	candidate := ExecutionCandidate{BinaryPath: "/reviewed/desktopctl", SHA256: strings.Repeat("a", 64),
		Web: ExecutionWeb{Package: "/reviewed/web.tgz", PackageSHA: strings.Repeat("b", 64),
			Lockfile: "/reviewed/pnpm-lock.yaml", LockfileSHA: strings.Repeat("c", 64),
			Revision: strings.Repeat("d", 40),
		},
	}
	fields := map[string]string{
		"execution_profile":             "execution-v1",
		"execution_binary_sha256":       candidate.SHA256,
		"execution_web_package_sha256":  candidate.Web.PackageSHA,
		"execution_web_lockfile_sha256": candidate.Web.LockfileSHA,
		"execution_web_revision":        candidate.Web.Revision,
	}
	manifest := &Manifest{LastRunUUID: "current", Builds: []ManifestBuild{{
		PackerRunUUID: "current", ArtifactID: "us-east-1:ami-candidate", CustomData: fields,
	}}}
	if err := ValidateExecutionCandidate(manifest, candidate); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"execution_web_package_sha256", "execution_web_lockfile_sha256", "execution_web_revision"} {
		value := fields[field]
		fields[field] = "substituted"
		if err := ValidateExecutionCandidate(manifest, candidate); err == nil {
			t.Errorf("accepted substituted %s", field)
		}
		fields[field] = value
	}
}
