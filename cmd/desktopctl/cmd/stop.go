package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/desktop"
	"github.com/orchael/desktopctl/internal/store"
	"github.com/spf13/cobra"
)

var stopCmd = &cobra.Command{
	Use:   "stop <desktop-id>",
	Short: "Stop a running desktop (hibernates when supported, otherwise powers off)",
	Args:  cobra.ExactArgs(1),
	RunE:  runStop,
}

var stopRetry bool

func init() {
	stopCmd.Flags().BoolVar(&stopRetry, "retry", false, "resume an interrupted stop after confirming the previous process exited")
	rootCmd.AddCommand(stopCmd)
}

func runStop(cmd *cobra.Command, args []string) (retErr error) {
	ctx := context.Background()
	id := args[0]

	s, err := openStore(ctx)
	if err != nil {
		return err
	}
	d, err := s.Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("desktop %q not found", id)
		}
		return err
	}
	if d.State == store.StateStopping && stopRetry {
		if err := requireStaleLifecycle(d, "stop", 30*time.Minute, time.Now()); err != nil {
			return err
		}
	} else if !canStopDesktop(d, stopRetry) {
		return fmt.Errorf("desktop %q is %s; stop requires a running desktop", id, d.State)
	}
	failedUnpark := isFailedUnparkStop(d, stopRetry)

	if d.InstanceID == "" {
		return fmt.Errorf("desktop %q has no instance ID — it may not be fully provisioned", id)
	}

	region := d.Region
	if region == "" {
		region = cfg.AWS.Region
	}
	awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
	if err != nil {
		return fmt.Errorf("AWS config: %w", err)
	}
	d, token, err := claimLifecycleOwner(ctx, s, d, store.StateStopping)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			if failedUnpark {
				_ = completeFailedUnparkStop(ctx, s, id, token, false)
			} else {
				_ = recordLifecycleFailure(ctx, s, id, token, "stop", retErr.Error())
			}
		}
	}()

	status, err := awsx.InstanceStatus(ctx, awsCfg, d.InstanceID)
	if err != nil {
		return err
	}
	hibernate := desktop.ShouldHibernate(d, status.HibernationConfigured)
	if status.State == "stopping" {
		if err := ec2.NewInstanceStoppedWaiter(ec2.NewFromConfig(awsCfg)).Wait(ctx, &ec2.DescribeInstancesInput{InstanceIds: []string{d.InstanceID}}, 10*time.Minute); err != nil {
			return fmt.Errorf("wait for interrupted stop: %w", err)
		}
	} else if status.State == "running" && !hibernate {
		fmt.Printf("Stopping instance %s (hibernation not configured) ...\n", d.InstanceID)
		if err := awsx.HaltInstance(ctx, awsCfg, d.InstanceID); err != nil {
			return err
		}
	} else if status.State == "running" {
		fmt.Printf("Hibernating instance %s ...\n", d.InstanceID)
		if err := awsx.StopInstance(ctx, awsCfg, d.InstanceID); err != nil {
			return err
		}
	} else if status.State != "stopped" {
		return fmt.Errorf("cannot stop desktop %s while instance is %s", id, status.State)
	}
	if failedUnpark {
		if err := completeFailedUnparkStop(ctx, s, id, token, true); err != nil {
			return err
		}
	} else {
		if err := completeLifecycle(ctx, s, id, token, store.StateStopping, store.StateStopped, "", store.StopReasonUserRequest); err != nil {
			return err
		}
	}
	if hibernate {
		fmt.Printf("Desktop %s hibernated.\n", id)
	} else {
		fmt.Printf("Desktop %s stopped.\n", id)
	}
	if failedUnpark {
		fmt.Printf("Desktop %s remains failed so its unpark error can be diagnosed or retried.\n", id)
	}
	return nil
}

func canStopDesktop(d *store.Desktop, retry bool) bool {
	return d.State == store.StateReady || d.State == store.StateUnhealthy ||
		(d.State == store.StateFailed && (d.FailurePhase == "unpark" || d.FailurePhase == "stop" && retry))
}

func isFailedUnparkStop(d *store.Desktop, retry bool) bool {
	return d.FailurePhase == "unpark" &&
		(d.State == store.StateFailed || d.State == store.StateStopping && retry)
}

// A failed unpark may leave a live EC2 instance. Stop it without erasing the
// original failure or making a broken desktop appear ready for a normal start.
func completeFailedUnparkStop(ctx context.Context, s store.Store, id, token string, stopped bool) error {
	d, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if d.State != store.StateStopping || d.LifecycleOperationToken != token || d.FailurePhase != "unpark" {
		return store.ErrStateConflict
	}
	d.State, d.LifecycleOperationToken = store.StateFailed, ""
	if stopped {
		d.StopReason = store.StopReasonUserRequest
		d.StoppedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return s.Update(ctx, d)
}
