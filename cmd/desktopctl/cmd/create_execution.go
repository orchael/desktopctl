package cmd

import (
	"errors"
	"fmt"

	"github.com/orchael/desktopctl/internal/provision"
	"github.com/spf13/cobra"
)

var createExecutionPlan string

func init() {
	createCmd.Flags().StringVar(&createExecutionPlan, "execution-create-plan", "", "bound private execution CREATE plan from the SaaS worker")
	_ = createCmd.Flags().MarkHidden("execution-create-plan")
}

const executionBootstrapProfile = "execution-v1"

var errExecutionLauncherUnavailable = errors.New("execution-v1 requires an exact trusted SaaS CREATE plan; no instance was launched")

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
