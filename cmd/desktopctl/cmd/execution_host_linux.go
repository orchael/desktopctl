package cmd

import (
	"context"
	"encoding/json"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/orchael/desktopctl/internal/executionworkspace"
	"github.com/spf13/cobra"
)

func init() {
	host := &cobra.Command{
		Use: "execution-host", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			authority, err := executionworkspace.ReadHostAuthority("/etc/desktopctl/execution-authority.json")
			if err != nil {
				return err
			}
			fence, err := executionworkspace.DesktopsHostFence(authority, nil)
			if err != nil {
				return err
			}
			return executionworkspace.RunExecutionHost(cmd.Context(), "/etc/desktopctl/execution-bootstrap.json", fence,
				func(ctx context.Context, region string) (executionworkspace.ExecutionSecrets, error) {
					cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
					if err != nil {
						return nil, err
					}
					return secretsmanager.NewFromConfig(cfg), nil
				})

		},
	}
	work := &cobra.Command{
		Use: "execution-bridge-work <lease-id>", Hidden: true, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return executionworkspace.RunIsolatedBridgeWork(cmd.Context(), args[0], nil)
		},
	}
	install := &cobra.Command{
		Use: "execution-authority-install", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			digest, err := executionworkspace.InstallHostAuthority(cmd.InOrStdin())
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				Digest string `json:"authorityDigest"`
			}{Digest: digest})
		},
	}
	rootCmd.AddCommand(host, work, install)
}
