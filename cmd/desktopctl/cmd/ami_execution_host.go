package cmd

import (
	"fmt"
	"regexp"

	"github.com/orchael/desktopctl/internal/packer"
)

var executionDebVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+~:-]{0,127}$`)
var executionFullRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)
var executionSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func prepareExecutionHostPins(candidate *packer.ExecutionCandidate, desktopSHA, desktopRevision string, bridge packer.ExecutionBridge) error {
	if candidate.BinaryPath == "" {
		if desktopSHA != "" || desktopRevision != "" || bridge != (packer.ExecutionBridge{}) {
			return fmt.Errorf("execution host pins require --execution-v1-binary")
		}
		return nil
	}
	if !executionSHA256.MatchString(desktopSHA) || !executionSHA256.MatchString(bridge.PackageSHA) ||
		!executionSHA256.MatchString(bridge.BinarySHA) ||
		!executionFullRevision.MatchString(desktopRevision) || !executionFullRevision.MatchString(bridge.Revision) ||
		!executionDebVersion.MatchString(bridge.Version) || bridge.Package == "" {
		return fmt.Errorf("execution-v1 requires both reviewed revisions, the bridgectl Debian package and version, and all three SHA-256 digests")
	}
	if desktopSHA != candidate.SHA256 {
		return fmt.Errorf("reviewed desktopctl binary SHA-256 mismatch")
	}
	packageFile, err := prepareExecutionCandidate(bridge.Package, false)
	if err != nil {
		return fmt.Errorf("read reviewed bridgectl package: %w", err)
	}
	if packageFile.SHA256 != bridge.PackageSHA {
		return fmt.Errorf("reviewed bridgectl package SHA-256 mismatch")
	}
	bridge.Package = packageFile.BinaryPath
	candidate.Revision = desktopRevision
	candidate.Bridge = bridge
	return nil
}
