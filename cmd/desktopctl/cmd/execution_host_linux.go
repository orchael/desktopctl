package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/orchael/desktopctl/internal/executionworkspace"
	"github.com/spf13/cobra"
)

func init() {
	host := &cobra.Command{
		Use: "execution-host", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			if err := executionworkspace.ProbeBrokerCgroup(); err != nil {
				return err
			}
			authority, err := executionworkspace.ReadHostAuthority("/etc/desktopctl/execution-authority.json")
			if err != nil {
				return err
			}
			fence, err := executionworkspace.DesktopsHostFence(authority, nil)
			if err != nil {
				return err
			}
			return executionworkspace.RunExecutionHost(ctx, "/etc/desktopctl/execution-bootstrap.json", fence,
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
	retrieve := &cobra.Command{
		Use: "execution-authority-retrieve", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Geteuid() != 0 {
				return executionworkspace.ErrExecutionAuthority
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 40*time.Second)
			defer cancel()
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4097))
			if err != nil || len(raw) > 4096 {
				return executionworkspace.ErrExecutionAuthority
			}
			var reference executionworkspace.AuthorityDelivery
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&reference) != nil || decoder.Decode(new(any)) != io.EOF {
				return executionworkspace.ErrExecutionAuthority
			}
			identity, err := imds.New(imds.Options{EnableFallback: aws.FalseTernary}).GetInstanceIdentityDocument(ctx, nil)
			if err != nil || identity == nil {
				return executionworkspace.ErrExecutionAuthority
			}
			cloud, err := config.LoadDefaultConfig(ctx, config.WithRegion(identity.Region), config.WithCredentialsProvider(ec2rolecreds.New(func(opts *ec2rolecreds.Options) {
				opts.Client = imds.New(imds.Options{EnableFallback: aws.FalseTernary})
			})))
			if err != nil {
				return executionworkspace.ErrExecutionAuthority
			}
			digest, err := executionworkspace.RetrieveExecutionAuthority(ctx, reference, executionworkspace.AuthorityInstance{
				AccountID: identity.AccountID, Region: identity.Region, InstanceID: identity.InstanceID,
			}, secretsmanager.NewFromConfig(cloud), executionworkspace.InstallHostAuthority, time.Now())
			if err != nil {
				return err
			}
			if err := awaitExecutionBroker(ctx, startExecutionBroker, connectExecutionGitBroker); err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"authorityDigest": digest})
		},
	}
	probe := &cobra.Command{
		Use: "execution-isolation-probe", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 25*time.Second)
			defer cancel()
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4097))
			if err != nil || len(raw) > 4096 {
				return executionworkspace.ErrIsolationProbe
			}
			var request struct {
				Challenge  string `json:"challenge"`
				InstanceID string `json:"instanceId"`
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF ||
				len(request.Challenge) != 64 || len(request.InstanceID) > 32 {
				return executionworkspace.ErrIsolationProbe
			}
			if err := executionworkspace.ProbeRunIsolation(ctx); err != nil {
				return err
			}
			identity, err := imds.New(imds.Options{EnableFallback: aws.FalseTernary}).GetInstanceIdentityDocument(ctx, nil)
			if err != nil || identity == nil || identity.InstanceID != request.InstanceID {
				return executionworkspace.ErrIsolationProbe
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{
				"challenge": request.Challenge, "instanceId": identity.InstanceID, "accountId": identity.AccountID, "region": identity.Region, "imageId": identity.ImageID,
			})
		},
	}
	receiptKey := &cobra.Command{
		Use: "execution-receipt-key-probe", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Geteuid() != 0 {
				return executionworkspace.ErrIsolationProbe
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4097))
			if err != nil || len(raw) > 4096 {
				return executionworkspace.ErrIsolationProbe
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			var binding executionworkspace.ReceiptKeyBinding
			if decoder.Decode(&binding) != nil || decoder.Decode(new(any)) != io.EOF {
				return executionworkspace.ErrIsolationProbe
			}
			identity, err := imds.New(imds.Options{EnableFallback: aws.FalseTernary}).GetInstanceIdentityDocument(ctx, nil)
			if err != nil || identity == nil {
				return executionworkspace.ErrIsolationProbe
			}
			proof, err := executionworkspace.ProvisionReceiptKey(ctx, binding, identity.InstanceID, identity.ImageID)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(proof)
		},
	}
	imageCapabilities := &cobra.Command{
		Use: "execution-image-capabilities", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				ProtocolVersion  int    `json:"protocolVersion"`
				BootstrapProfile string `json:"bootstrapProfile"`
				LaunchAvailable  bool   `json:"launchAvailable"`
			}{ProtocolVersion: 1, BootstrapProfile: executionBootstrapProfile, LaunchAvailable: false})
		},
	}
	rootCmd.AddCommand(host, work, install, retrieve, probe, receiptKey, imageCapabilities)
}

func startExecutionBroker(ctx context.Context) error {
	return exec.CommandContext(ctx, "/usr/bin/systemctl", "start", "desktopctl-execution-broker.service").Run()
}

func awaitExecutionBroker(ctx context.Context, start func(context.Context) error, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ctx.Err() != nil || start(ctx) != nil {
		return executionworkspace.ErrExecutionAuthority
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		conn, err := connect(ctx)
		if err == nil && conn != nil {
			if conn.Close() != nil || ctx.Err() != nil {
				return executionworkspace.ErrExecutionAuthority
			}
			return nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return executionworkspace.ErrExecutionAuthority
}
