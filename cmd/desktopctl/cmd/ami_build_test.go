package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/config"
	"github.com/orchael/desktopctl/internal/packer"
	"github.com/orchael/desktopctl/internal/store"
)

func TestPublicAMIBuildSkipsStoreAndConfig(t *testing.T) {
	previousCfg := cfg
	cfg = &config.Config{Fleet: config.FleetConfig{AMITableName: "missing-table"}}
	t.Cleanup(func() { cfg = previousCfg })
	amiStore, err := openBuildAMIStore(context.Background(), true)
	if err != nil || amiStore != nil {
		t.Fatalf("public build opened an AMI store: store=%v err=%v", amiStore, err)
	}
	var output bytes.Buffer
	regions := []string{"us-east-1", "ca-central-1"}
	amiIDs := map[string]string{"us-east-1": "ami-primary", "ca-central-1": "ami-copy"}
	if err := finishAMIBuild(context.Background(), regions, amiIDs, "20261020-000000", true, nil, cfg, "", &output); err != nil {
		t.Fatal(err)
	}
	if cfg.Desktop.ActiveAMI != nil {
		t.Fatal("public build should not set active AMI pins")
	}
	for _, want := range []string{"us-east-1: ami-primary (public)", "ca-central-1: ami-copy (public)"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("public build output missing %q: %s", want, output.String())
		}
	}
}

func TestFinalizeAMIVisibility(t *testing.T) {
	ctx := context.Background()
	regions := []string{"us-east-1", "us-west-2"}
	ids := map[string]string{"us-east-1": "ami-one", "us-west-2": "ami-two"}
	tests := []struct {
		name    string
		public  bool
		tagErr  error
		want    string
		wantErr bool
	}{
		{name: "private", want: "tag"},
		{name: "public", public: true, want: "tag,publish"},
		{name: "tag failure leaves public images private", public: true, tagErr: errors.New("tag failed"), want: "tag", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			tag := func(_ context.Context, gotRegions []string, gotIDs map[string]string) error {
				if !reflect.DeepEqual(gotRegions, regions) || !reflect.DeepEqual(gotIDs, ids) {
					t.Fatal("tag received unexpected regions or AMI IDs")
				}
				calls = append(calls, "tag")
				return tt.tagErr
			}
			publish := func(_ context.Context, gotRegions []string, gotIDs map[string]string) error {
				if !reflect.DeepEqual(gotRegions, regions) || !reflect.DeepEqual(gotIDs, ids) {
					t.Fatal("publish received unexpected regions or AMI IDs")
				}
				calls = append(calls, "publish")
				return nil
			}
			err := finalizeAMIVisibility(ctx, regions, ids, tt.public, tag, publish)
			if (err != nil) != tt.wantErr || strings.Join(calls, ",") != tt.want {
				t.Fatalf("calls=%v err=%v; want calls=%s error=%v", calls, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestPublicAMIBuildWithConfigSavesPinsWithoutStore(t *testing.T) {
	buildCfg := &config.Config{}
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	var output bytes.Buffer
	if err := finishAMIBuild(context.Background(), []string{"us-east-1"}, map[string]string{"us-east-1": "ami-public"}, "20261020-000000", true, nil, buildCfg, configPath, &output); err != nil {
		t.Fatal(err)
	}
	if buildCfg.Desktop.ActiveAMI["us-east-1"] != "ami-public" {
		t.Fatalf("active AMI = %q", buildCfg.Desktop.ActiveAMI["us-east-1"])
	}
	saved, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("public build did not write explicit config: %v", err)
	}
	if saved.Desktop.ActiveAMI["us-east-1"] != "ami-public" {
		t.Fatalf("saved active AMI = %q", saved.Desktop.ActiveAMI["us-east-1"])
	}
}

func TestPrivateAMIBuildPersistsResults(t *testing.T) {
	ctx := context.Background()
	amiStore := store.NewInMemoryAMIStore()
	buildCfg := &config.Config{}
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	var output bytes.Buffer
	if err := finishAMIBuild(ctx, []string{"us-east-1"}, map[string]string{"us-east-1": "ami-private"}, "20261020-000000", false, amiStore, buildCfg, configPath, &output); err != nil {
		t.Fatal(err)
	}
	if buildCfg.Desktop.ActiveAMI["us-east-1"] != "ami-private" {
		t.Fatalf("active AMI = %q", buildCfg.Desktop.ActiveAMI["us-east-1"])
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("private build did not write config: %v", err)
	}
	if _, err := amiStore.GetAMI(ctx, "us-east-1", "ami-private"); err != nil {
		t.Fatalf("private build did not record AMI history: %v", err)
	}
}

func TestNovncVersionFromAMIName(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{"novnc-desktop-ubuntu-24.04-elementary-20260525-005909", "20260525-005909"},
		{"novnc-desktop-ubuntu-24.04-elementary-20260101-120000", "20260101-120000"},
		{"novnc-desktop-ubuntu-22.04-elementary-20261227-160536", "20261227-160536"},
		{"novnc-desktop-ubuntu-22.04-hibernate-test-elementary-20261227-160536", "20261227-160536"},
		{"novnc-desktop-ubuntu-22.04-hibernate-test-openbox-20261227-160536", ""},
		{"some-other-ami-name", ""},
		{"", ""},
		{novncAMINamePrefix, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := novncVersionFromAMIName(tt.name)
			if got != tt.want {
				t.Errorf("novncVersionFromAMIName(%q) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestParseAMIRegions(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		fallback string
		want     []string
		wantErr  bool
	}{
		{name: "fallback", fallback: "us-east-1", want: []string{"us-east-1"}},
		{name: "multiple", raw: "us-east-1, us-west-2", want: []string{"us-east-1", "us-west-2"}},
		{name: "deduplicate", raw: "us-east-1,us-east-1", want: []string{"us-east-1"}},
		{name: "missing", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAMIRegions(tt.raw, tt.fallback)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error: got %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("regions: got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestSelectedRegionAMIs(t *testing.T) {
	manifest := map[string]string{"us-east-1": "ami-primary", "us-west-2": "ami-copy", "eu-west-1": "ami-unrequested"}
	selected, err := selectedRegionAMIs(manifest, []string{"us-east-1", "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(selected, map[string]string{"us-east-1": "ami-primary", "us-west-2": "ami-copy"}) {
		t.Fatalf("selected AMIs = %#v", selected)
	}
	if _, err := selectedRegionAMIs(manifest, []string{"us-east-1", "ca-central-1"}); err == nil || !strings.Contains(err.Error(), "ca-central-1") {
		t.Fatalf("missing copy should fail with region context: %v", err)
	}
}

func TestSharedAMITagInputTargetsOnlyImage(t *testing.T) {
	const amiID = "ami-built"
	info := &awsx.AMIInfo{ID: amiID, Tags: map[string]string{
		"BridgeVersion": "v1.13.2", "HibernationVerified": "false",
		"ManagedProviderHelperSHA256": strings.Repeat("a", 64),
	}}
	input, err := sharedAMITagInput(amiID, info)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(input.Resources, []string{amiID}) {
		t.Fatalf("tagged resources = %v, want only %s", input.Resources, amiID)
	}
	got := map[string]string{}
	for _, tag := range input.Tags {
		got[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	want := map[string]string{
		"ec2:SharedTag/BridgeVersion":               "v1.13.2",
		"ec2:SharedTag/ManagedProviderHelperSHA256": strings.Repeat("a", 64),
		"ec2:SharedTag/HibernationVerified":         "false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shared tags = %v, want %v", got, want)
	}
	sharedImage := &awsx.AMIInfo{Tags: got}
	if digest := awsx.AMIMetadataTag(sharedImage, "ManagedProviderHelperSHA256"); digest != strings.Repeat("a", 64) {
		t.Fatalf("recipient-visible helper digest = %q", digest)
	}
	for _, tc := range []struct {
		name string
		id   string
		info *awsx.AMIInfo
	}{
		{name: "different image", id: "ami-other", info: info},
		{name: "missing image", id: amiID},
		{name: "missing version", id: amiID, info: &awsx.AMIInfo{ID: amiID, Tags: map[string]string{"HibernationVerified": "false"}}},
		{name: "missing helper digest", id: amiID, info: &awsx.AMIInfo{ID: amiID, Tags: map[string]string{"BridgeVersion": "v1.14.3", "HibernationVerified": "false"}}},
		{name: "malformed helper digest", id: amiID, info: &awsx.AMIInfo{ID: amiID, Tags: map[string]string{"BridgeVersion": "v1.14.3", "HibernationVerified": "false", "ManagedProviderHelperSHA256": "bad"}}},
		{name: "verified before testing", id: amiID, info: &awsx.AMIInfo{ID: amiID, Tags: map[string]string{"BridgeVersion": "v1.13.2", "HibernationVerified": "true"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sharedAMITagInput(tc.id, tc.info); err == nil {
				t.Fatal("invalid AMI metadata was accepted")
			}
		})
	}
}

func TestMissingAMITableError(t *testing.T) {
	err := missingAMITableError("desktopctl-ami-dev", "us-east-2", "dev")
	msg := err.Error()
	for _, want := range []string{"desktopctl-ami-dev", "us-east-2", "init-foundation", "dev"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missingAMITableError() = %q, want it to contain %q", msg, want)
		}
	}
}

func TestRequirePublicAMISharing(t *testing.T) {
	if err := requirePublicAMISharing("ca-central-1", "unblocked", "account"); err != nil {
		t.Fatalf("unblocked region rejected: %v", err)
	}
	for _, state := range []string{"block-new-sharing", ""} {
		err := requirePublicAMISharing("ca-central-1", state, "account")
		if err == nil || !strings.Contains(err.Error(), "ca-central-1") {
			t.Errorf("state %q should stop the build with regional context, got %v", state, err)
		}
	}
}

func TestExecutionCandidatePreflightRejectsPublicAMI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktopctl-linux-amd64")
	if err := os.WriteFile(path, []byte("reviewed fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareExecutionCandidate(path, true); err == nil {
		t.Fatal("public execution image allowed")
	}
	candidate, err := prepareExecutionCandidate(path, false)
	if err != nil || candidate.BinaryPath != path || len(candidate.SHA256) != 64 {
		t.Fatalf("candidate rejected: %v", err)
	}
}

func TestExecutionCandidateRequiresExplicitBaseAMI(t *testing.T) {
	previousBinary, previousBase, previousPublic := amiExecutionBinary, amiBaseAMI, amiPublic
	t.Cleanup(func() {
		amiExecutionBinary, amiBaseAMI, amiPublic = previousBinary, previousBase, previousPublic
	})
	amiExecutionBinary = filepath.Join(t.TempDir(), "desktopctl-linux-amd64")
	amiBaseAMI = ""
	amiPublic = false
	if err := os.WriteFile(amiExecutionBinary, []byte("reviewed fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := runAmiBuild(nil, nil); err == nil || !strings.Contains(err.Error(), "requires --base-ami") {
		t.Fatalf("expected explicit base AMI error before Packer preflight, got %v", err)
	}
}

func TestExecutionHostPinsRequireExactDigestsAndRevisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridgectl.deb")
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	revision := strings.Repeat("a", 40)
	bridge := packer.ExecutionBridge{Package: path, PackageSHA: digest,
		BinarySHA: strings.Repeat("b", 64), Version: "1.8.0+reviewed", Revision: strings.Repeat("b", 40)}
	for _, tc := range []struct {
		name, binary, hash, revision string
		change                       func(*packer.ExecutionBridge)
		ok                           bool
	}{
		{name: "matching pins", binary: path, hash: digest, revision: revision, ok: true},
		{name: "missing desktop digest", binary: path, revision: revision},
		{name: "substituted desktop digest", binary: path, hash: strings.Repeat("c", 64), revision: revision},
		{name: "substituted package digest", binary: path, hash: digest, revision: revision, change: func(b *packer.ExecutionBridge) { b.PackageSHA = strings.Repeat("c", 64) }},
		{name: "floating bridge revision", binary: path, hash: digest, revision: revision, change: func(b *packer.ExecutionBridge) { b.Revision = "main" }},
		{name: "bridge inputs on standard build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := bridge
			if tc.change != nil {
				tc.change(&pin)
			}
			candidate := packer.ExecutionCandidate{BinaryPath: tc.binary, SHA256: digest}
			err := prepareExecutionHostPins(&candidate, tc.hash, tc.revision, pin)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected pin validation result: %v", err)
			}
			if tc.ok && (candidate.Revision != revision || candidate.Bridge != bridge) {
				t.Fatal("verified pins were not propagated")
			}
		})
	}
}

func TestPrepareExecutionWebRequiresReviewedPrivateInputs(t *testing.T) {
	dir := t.TempDir()
	packagePath, lockfilePath := filepath.Join(dir, "package.tgz"), filepath.Join(dir, "pnpm-lock.yaml")
	for _, path := range []string{packagePath, lockfilePath} {
		if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const digest = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	valid := packer.ExecutionWeb{
		Package: packagePath, PackageSHA: digest,
		Lockfile: lockfilePath, LockfileSHA: digest,
		Revision: strings.Repeat("a", 40),
	}
	for _, tc := range []struct {
		name   string
		change func(*packer.ExecutionWeb)
		want   string
	}{
		{"valid", func(_ *packer.ExecutionWeb) {}, ""},
		{"missing package", func(w *packer.ExecutionWeb) { w.Package = "" }, "package"},
		{"missing lockfile", func(w *packer.ExecutionWeb) { w.Lockfile = "" }, "lockfile"},
		{"tampered package", func(w *packer.ExecutionWeb) { w.PackageSHA = strings.Repeat("0", 64) }, "package: SHA-256 mismatch"},
		{"tampered lockfile", func(w *packer.ExecutionWeb) { w.LockfileSHA = strings.Repeat("0", 64) }, "lockfile: SHA-256 mismatch"},
		{"missing revision", func(w *packer.ExecutionWeb) { w.Revision = "" }, "reviewed source commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := valid
			tc.change(&input)
			web, err := prepareExecutionWeb(true, input)
			if tc.want == "" {
				if err != nil || web != valid {
					t.Fatalf("valid inputs rejected: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
	if _, err := prepareExecutionWeb(false, valid); err == nil {
		t.Fatal("standard build accepted local artifacts")
	}
	if _, err := prepareExecutionWeb(false, packer.ExecutionWeb{}); err != nil {
		t.Fatalf("standard registry build rejected: %v", err)
	}
}
