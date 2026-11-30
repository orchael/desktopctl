package cmd

import (
	"errors"
	"fmt"

	"github.com/orchael/desktopctl/internal/provision"
	"github.com/spf13/cobra"
)

const executionBootstrapProfile = "execution-v1"

var errExecutionLauncherUnavailable = errors.New("execution-v1 requires a trusted lease-fence provider and isolated Bridge launcher; no instance was launched")

// handleCreateBootstrapProfile runs before tool discovery, credential loading
// or infrastructure mutation. Preview renders the execution-specific user data.
func handleCreateBootstrapProfile(cmd *cobra.Command, profile string, preview bool, environment, region, owner string) (bool, error) {
	switch profile {
	case "standard":
		return false, nil
	case executionBootstrapProfile:
		if !preview {
			return true, errExecutionLauncherUnavailable
		}
		rendered, err := provision.RenderExecutionLaunchCloudInit(environment, region, owner)
		if err != nil {
			return true, err
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), rendered)
		return true, err
	default:
		return true, fmt.Errorf("unknown bootstrap profile %q", profile)
	}
}
