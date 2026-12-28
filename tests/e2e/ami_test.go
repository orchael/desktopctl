package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/orchael/desktopctl/internal/version"
)

func TestSmokeCLIVersionRejectsStaleOrMalformedBinary(t *testing.T) {
	for _, tc := range []struct {
		output string
		valid  bool
	}{
		{output: "desktopctl 0.11.1\n", valid: true},
		{output: "desktopctl unversioned\n"},
		{output: "other 0.11.1\n"},
		{output: "desktopctl 0.11.1 extra\n"},
	} {
		got, err := smokeCLIVersion(context.Background(), func(_ context.Context, program string, args []string, _ []byte) ([]byte, error) {
			if program != "candidate-cli" || len(args) != 1 || args[0] != "version" {
				t.Fatalf("unexpected CLI probe: %s %v", program, args)
			}
			return []byte(tc.output), nil
		}, "candidate-cli")
		if (err == nil) != tc.valid || (tc.valid && got != "0.11.1") {
			t.Fatalf("output %q: version=%q error=%v", tc.output, got, err)
		}
	}
}

func TestSmokeCLIRevisionRequiresCleanMatchingBuildMetadata(t *testing.T) {
	revision := strings.Repeat("a", 40)
	for _, tc := range []struct {
		metadata string
		valid    bool
	}{
		{metadata: "build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=false\n", valid: true},
		{metadata: "build\tvcs.revision=" + revision + "\nbuild\tvcs.modified=true\n"},
		{metadata: "build\tvcs.modified=false\n"},
	} {
		got, modified, err := smokeCLIRevision(context.Background(), func(_ context.Context, program string, args []string, _ []byte) ([]byte, error) {
			if program != "go" || strings.Join(args, " ") != "version -m candidate-cli" {
				t.Fatalf("unexpected revision probe: %s %v", program, args)
			}
			return []byte(tc.metadata), nil
		}, "candidate-cli")
		if (err == nil && !modified && got == revision) != tc.valid {
			t.Fatalf("metadata %q: revision=%q modified=%v error=%v", tc.metadata, got, modified, err)
		}
	}
}

func TestSmokeCheckoutVersion(t *testing.T) {
	previous := version.Version
	t.Cleanup(func() { version.Version = previous })
	version.Version = "0.11.0"
	for _, tc := range []struct {
		name    string
		status  string
		err     error
		version string
		want    string
	}{
		{name: "clean", version: "0.11.0", want: "0.11.0"},
		{name: "tracked change", status: " M tests/e2e/ami.go\n"},
		{name: "untracked change", status: "?? tests/e2e/new.go\n"},
		{name: "git unavailable", err: errors.New("git failed")},
		{name: "unversioned", version: "unversioned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version.Version = tc.version
			if version.Version == "" {
				version.Version = "0.11.0"
			}
			called := false
			got, _ := smokeCheckoutVersion(context.Background(), func(_ context.Context, program string, args []string, _ []byte) ([]byte, error) {
				called = true
				if program != "git" || strings.Join(args, " ") != "status --porcelain=v1 --untracked-files=all" {
					t.Fatalf("unexpected version probe: %s %v", program, args)
				}
				return []byte(tc.status), tc.err
			})
			if got != tc.want {
				t.Fatalf("version = %q, want %q", got, tc.want)
			}
			if called != (tc.version != "unversioned") {
				t.Fatalf("git called = %v", called)
			}
		})
	}
}

func smokeImage(id, name, created, release string) ec2types.Image {
	return ec2types.Image{
		ImageId: aws.String(id), Name: aws.String(name), CreationDate: aws.String(created),
		State: ec2types.ImageStateAvailable, Architecture: ec2types.ArchitectureValuesX8664,
		RootDeviceType: ec2types.DeviceTypeEbs, VirtualizationType: ec2types.VirtualizationTypeHvm,
		Tags: []ec2types.Tag{{Key: aws.String("DesktopctlVersion"), Value: aws.String(release)}},
	}
}

func TestSelectSmokeAMIPinsVersionOrNewest(t *testing.T) {
	old := smokeImage("ami-11111111111111111", "desktopctl-v0-old", "2026-01-01T00:00:00.000Z", "0.11.0")
	newMatching := smokeImage("ami-22222222222222222", "desktopctl-v0-new", "2026-02-01T00:00:00.000Z", "0.11.0")
	newDifferent := smokeImage("ami-33333333333333333", "desktopctl-v1-new", "2026-03-01T00:00:00.000Z", "1.0.0")
	images := []ec2types.Image{newDifferent, old, newMatching}
	for _, tc := range []struct{ release, want string }{
		{"0.11.0", "ami-22222222222222222"},
		{"", "ami-33333333333333333"},
	} {
		got, err := selectSmokeAMI(images, tc.release)
		if err != nil || got != tc.want {
			t.Fatalf("release %q: got %q, want %q: %v", tc.release, got, tc.want, err)
		}
	}
	if _, err := selectSmokeAMI(images, "2.0.0"); err == nil {
		t.Fatal("accepted AMI with a different version")
	}
}

func TestSelectSmokeAMIRejectsIncompatibleImages(t *testing.T) {
	good := smokeImage("ami-11111111111111111", "desktopctl-v0-good", "2026-01-01T00:00:00.000Z", "0.11.0")
	badState := smokeImage("ami-22222222222222222", "desktopctl-v0-bad", "2026-05-01T00:00:00.000Z", "0.11.0")
	badState.State = ec2types.ImageStatePending
	badArch := smokeImage("ami-33333333333333333", "desktopctl-v0-arm", "2026-05-01T00:00:00.000Z", "0.11.0")
	badArch.Architecture = ec2types.ArchitectureValuesArm64
	badName := smokeImage("ami-44444444444444444", "unrelated-v0", "2026-05-01T00:00:00.000Z", "0.11.0")
	badRoot := smokeImage("ami-55555555555555555", "desktopctl-v0-instance", "2026-05-01T00:00:00.000Z", "0.11.0")
	badRoot.RootDeviceType = ec2types.DeviceTypeInstanceStore
	got, err := selectSmokeAMI([]ec2types.Image{badState, badArch, badName, badRoot, good}, "")
	if err != nil || got != aws.ToString(good.ImageId) {
		t.Fatalf("got %q, want compatible image: %v", got, err)
	}
}

func TestSelectSmokeAMIAcceptsSharedVersionTag(t *testing.T) {
	image := smokeImage("ami-11111111111111111", "desktopctl-v0-shared", "2026-01-01T00:00:00.000Z", "old")
	image.Tags = append(image.Tags, ec2types.Tag{Key: aws.String("ec2:SharedTag/DesktopctlVersion"), Value: aws.String("0.11.0")})
	got, err := selectSmokeAMI([]ec2types.Image{image}, "0.11.0")
	if err != nil || got != aws.ToString(image.ImageId) {
		t.Fatalf("shared tag: got %q: %v", got, err)
	}
}
