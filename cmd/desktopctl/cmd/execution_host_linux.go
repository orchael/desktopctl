package cmd

import (
	"github.com/orchael/desktopctl/internal/executionworkspace"
	"github.com/spf13/cobra"
)

func init() {
	host := &cobra.Command{
		Use: "execution-host", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return executionworkspace.RunExecutionHost(cmd.Context(), "/etc/desktopctl/execution-bootstrap.json", nil, nil)
		},
	}
	work := &cobra.Command{
		Use: "execution-bridge-work <lease-id>", Hidden: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return executionworkspace.RunIsolatedBridgeWork(cmd.Context(), args[0], nil)
		},
	}
	rootCmd.AddCommand(host, work)
}
