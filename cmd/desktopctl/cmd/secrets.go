package cmd

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	secretsmanagertypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/orchael/desktopctl/internal/awsx"
	"github.com/orchael/desktopctl/internal/store"
	"github.com/spf13/cobra"
)

var secretsCmd = &cobra.Command{
	Use:   "secrets",
	Short: "Manage desktop secrets",
}

var (
	secretsReloadRequiredSecret string
	secretsReloadRequiredRegion string
)

var secretsReloadCmd = &cobra.Command{
	Use:   "reload <desktop-id>",
	Short: "Reload AWS Secrets Manager values on a running desktop",
	Long: `reload re-fetches every currently configured secret path from the fleet record
and rewrites both the systemd user environment file and the shell-sourceable env
file and bridgectl agents.env on the running desktop. The bridge and active
provider processes are stopped, local Codex auth caches are cleared, and the
bridge is restarted. Start or resume sessions afterward. Retrieval failures
leave existing credentials and sessions untouched.

Secret operations on the same desktop fail fast if another operation is active.
After an interrupted operation, run reload to reconcile the desktop with the
authoritative fleet secret list before adding or removing paths.

Automation that has just updated one secret can pass --require-secret and
--require-region. Reload then fails before credential mutation unless that
exact path is tracked for the desktop and its recorded AWS region matches.

The desktop must be running and reachable via SSH. Use "desktopctl ssh" to
verify connectivity before running this command.`,
	Args: cobra.ExactArgs(1),
	RunE: runSecretsReload,
}

var secretsAddCmd = &cobra.Command{
	Use:   "add <desktop-id> <secret-path> [<secret-path> ...]",
	Short: "Add one or more secrets to a running desktop",
	Long: `add appends one or more AWS Secrets Manager paths to the desktop's secret list,
injects their values into the running instance, and persists the updated list so
future reloads include the new paths.

The desktop must be running and reachable via SSH.`,
	Args: cobra.MinimumNArgs(2),
	RunE: runSecretsAdd,
}

var secretsRemoveCmd = &cobra.Command{
	Use:   "remove <desktop-id> <secret-path> [<secret-path> ...]",
	Short: "Remove one or more secrets from a running desktop",
	Long: `remove deletes one or more AWS Secrets Manager paths from the desktop's
configured secret list, rewrites the running instance's secret environment files
without those paths, and persists the updated list so future reloads exclude
them.

The desktop must be running and reachable via SSH.`,
	Args: cobra.MinimumNArgs(2),
	RunE: runSecretsRemove,
}

func init() {
	secretsReloadCmd.Flags().StringVar(&secretsReloadRequiredSecret, "require-secret", "", "fail unless this exact secret path is configured")
	secretsReloadCmd.Flags().StringVar(&secretsReloadRequiredRegion, "require-region", "", "fail unless the desktop uses this exact AWS region")
	secretsCmd.AddCommand(secretsReloadCmd)
	secretsCmd.AddCommand(secretsAddCmd)
	secretsCmd.AddCommand(secretsRemoveCmd)
	rootCmd.AddCommand(secretsCmd)
}

func runSecretsReload(cmd *cobra.Command, args []string) error {
	if err := requireTools("ssh"); err != nil {
		return err
	}
	if cfg.Desktop.SSHKeyPath == "" {
		return fmt.Errorf("desktop.ssh_key_path is not set in config; cannot run remote commands")
	}

	ctx := cmd.Context()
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

	if d.Hostname == "" {
		return fmt.Errorf("desktop %q has no hostname — is it running?", id)
	}
	region := d.Region
	if region == "" {
		region = cfg.AWS.Region
	}
	paths := trackedSecretPaths(cfg.GitHub.AgentSecret, d.Secrets)
	if err := validateSecretsReloadRequirements(paths, region, secretsReloadRequiredSecret, secretsReloadRequiredRegion); err != nil {
		return err
	}
	d, op, token, err := beginDesktopSecrets(ctx, s, d, true)
	if err != nil {
		return err
	}
	defer op.Close()
	// BeginSecretOperation returns a fresh, fenced fleet snapshot. Recheck the
	// guard against it so a concurrent metadata update cannot redirect reload.
	region = d.Region
	if region == "" {
		region = cfg.AWS.Region
	}
	paths = trackedSecretPaths(cfg.GitHub.AgentSecret, d.Secrets)
	if err := validateSecretsReloadRequirements(paths, region, secretsReloadRequiredSecret, secretsReloadRequiredRegion); err != nil {
		return err
	}
	if len(d.Secrets) == 0 && !op.pending {
		return fmt.Errorf("desktop %q has no secrets configured", id)
	}

	fmt.Printf("Reloading %d secret(s) on %s (%s)...\n", len(d.Secrets), id, d.Hostname)

	agentPath, desktopPaths, replaceAgent := explicitReloadSecretPaths(d, cfg.GitHub.AgentSecret, paths)
	script := buildSecretsReloadScript(agentPath, desktopPaths, region, replaceAgent)
	if err := op.Run(script); err != nil {
		return fmt.Errorf("secrets reload failed: %w", err)
	}
	if replaceAgent {
		return commitDesktopSecrets(ctx, s, d.DesktopID, token, paths, &agentPath, op)
	}
	return commitDesktopSecrets(ctx, s, d.DesktopID, token, paths, nil, op)
}

func validateSecretsReloadRequirements(paths []string, desktopRegion, requiredSecret, requiredRegion string) error {
	if requiredSecret != "" && !containsString(paths, requiredSecret) {
		return fmt.Errorf("required secret %q is not configured for this desktop; run `desktopctl secrets add <desktop-id> %s` first", requiredSecret, requiredSecret)
	}
	if requiredRegion != "" && desktopRegion != requiredRegion {
		return fmt.Errorf("required secret region mismatch: desktop uses %q, updated secret uses %q", desktopRegion, requiredRegion)
	}
	return nil
}

func runSecretsAdd(cmd *cobra.Command, args []string) error {
	if err := requireTools("ssh"); err != nil {
		return err
	}
	if cfg.Desktop.SSHKeyPath == "" {
		return fmt.Errorf("desktop.ssh_key_path is not set in config; cannot run remote commands")
	}

	ctx := cmd.Context()
	id := args[0]
	newPaths := args[1:]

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

	if d.Hostname == "" {
		return fmt.Errorf("desktop %q has no hostname — is it running?", id)
	}

	d, op, token, err := beginDesktopSecrets(ctx, s, d, false)
	if err != nil {
		return err
	}
	defer op.Close()

	region := d.Region
	if region == "" {
		region = cfg.AWS.Region
	}

	// Verify each new path exists in Secrets Manager before touching anything.
	awsCfg, err := awsx.LoadConfig(ctx, region, cfg.AWS.Profile)
	if err != nil {
		return fmt.Errorf("load AWS config to validate secrets: %w", err)
	}
	for _, path := range newPaths {
		fmt.Printf("Checking secret %s ...\n", path)
		ok, err := awsx.SecretExists(ctx, awsCfg, path)
		if err != nil {
			return fmt.Errorf("check secret %s: %w", path, err)
		}
		if !ok {
			return fmt.Errorf("secret %q not found in Secrets Manager (region %s)", path, region)
		}
	}

	toAdd, reloadPaths := secretPathsAfterAdd(d.Secrets, newPaths)
	reloadPaths = trackedSecretPaths(cfg.GitHub.AgentSecret, reloadPaths)
	if err := validateAddedSecretsAgainstBridge(ctx, d, reloadPaths, awsCfg); err != nil {
		return err
	}
	for _, p := range newPaths {
		if !containsString(toAdd, p) {
			fmt.Printf("Secret %s already configured on %s, skipping\n", p, id)
		}
	}
	if len(toAdd) == 0 {
		fmt.Println("No new secrets to add.")
		return nil
	}

	// Inject all configured secrets because the remote script rewrites the
	// desktop env files atomically instead of appending to them.
	fmt.Printf("Reloading %d configured secret(s) on %s (%s), including %d new...\n", len(reloadPaths), id, d.Hostname, len(toAdd))
	agentPath, desktopPaths, replaceAgent := reloadSecretPaths(d, cfg.GitHub.AgentSecret, reloadPaths)
	script := buildSecretsReloadScript(agentPath, desktopPaths, region, replaceAgent)
	if err := op.Run(script); err != nil {
		return fmt.Errorf("secrets inject failed: %w", err)
	}

	var agentUpdate *string
	if replaceAgent {
		agentUpdate = &agentPath
	}
	if err := commitDesktopSecrets(ctx, s, id, token, reloadPaths, agentUpdate, op); err != nil {
		return err
	}

	fmt.Printf("Added %d secret(s) to %s: %s\n", len(toAdd), id, strings.Join(toAdd, ", "))
	return nil
}

func validateAddedSecretsAgainstBridge(ctx context.Context, d *store.Desktop, newPaths []string, awsCfg aws.Config) error {
	client := secretsmanager.NewFromConfig(awsCfg)
	resolve := func(ctx context.Context, secretID string) (string, error) {
		return resolveSecretARN(ctx, client, secretID)
	}
	return validateAddedSecretARNs(ctx, d, newPaths, resolve)
}

func validateAddedSecretARNs(ctx context.Context, d *store.Desktop, newPaths []string, resolve func(context.Context, string) (string, error)) error {
	bridgePath, _, err := restoreBridgeSecretPaths(d, nil)
	if err != nil || bridgePath == "" {
		return err
	}
	for _, path := range newPaths {
		if path == bridgePath {
			return fmt.Errorf("Bridge enrollment secret must be separate from provider and desktop environment secrets")
		}
	}
	pinnedARN := d.RestoreSpec.BridgeEnrollmentSecretARN
	currentARN, err := resolve(ctx, bridgePath)
	if err != nil {
		var missing *secretsmanagertypes.ResourceNotFoundException
		if pinnedARN == "" || !errors.As(err, &missing) {
			return fmt.Errorf("resolve Bridge enrollment secret identity: %w", err)
		}
	}
	for _, path := range newPaths {
		arn, err := resolve(ctx, path)
		if err != nil {
			return fmt.Errorf("resolve desktop secret identity for %q: %w", path, err)
		}
		if arn == pinnedARN || (currentARN != "" && arn == currentARN) {
			return fmt.Errorf("Bridge enrollment secret must be separate from provider and desktop environment secrets")
		}
	}
	return nil
}

func runSecretsRemove(cmd *cobra.Command, args []string) error {
	if err := requireTools("ssh"); err != nil {
		return err
	}
	if cfg.Desktop.SSHKeyPath == "" {
		return fmt.Errorf("desktop.ssh_key_path is not set in config; cannot run remote commands")
	}

	ctx := cmd.Context()
	id := args[0]
	removePaths := args[1:]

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

	if d.Hostname == "" {
		return fmt.Errorf("desktop %q has no hostname — is it running?", id)
	}

	d, op, token, err := beginDesktopSecrets(ctx, s, d, false)
	if err != nil {
		return err
	}
	defer op.Close()
	toRemove, remainingPaths := secretPathsAfterRemove(d.Secrets, removePaths)
	remainingPaths = trackedSecretPaths(cfg.GitHub.AgentSecret, remainingPaths)
	for _, p := range removePaths {
		if !containsString(toRemove, p) {
			fmt.Printf("Secret %s is not configured on %s, skipping\n", p, id)
		}
	}
	if len(toRemove) == 0 {
		fmt.Println("No configured secrets to remove.")
		return nil
	}

	var script string
	agentPath, desktopPaths, replaceAgent := removeSecretReloadPaths(d, cfg.GitHub.AgentSecret, remainingPaths, toRemove)
	if len(remainingPaths) == 0 {
		fmt.Printf("Clearing desktop secret files on %s (%s); removing %d secret(s)...\n", id, d.Hostname, len(toRemove))
		script = buildSecretsClearScript(replaceAgent)
	} else {
		region := d.Region
		if region == "" {
			region = cfg.AWS.Region
		}
		fmt.Printf("Reloading %d remaining secret(s) on %s (%s); removing %d...\n", len(remainingPaths), id, d.Hostname, len(toRemove))
		script = buildSecretsRemoveReloadScript(agentPath, desktopPaths, region, replaceAgent)
	}
	if err := op.Run(script); err != nil {
		return fmt.Errorf("secrets remove failed: %w", err)
	}

	var agentUpdate *string
	if replaceAgent {
		agentUpdate = &agentPath
	}
	if err := commitDesktopSecrets(ctx, s, id, token, remainingPaths, agentUpdate, op); err != nil {
		return err
	}

	fmt.Printf("Removed %d secret(s) from %s: %s\n", len(toRemove), id, strings.Join(toRemove, ", "))
	return nil
}

func secretPathsAfterAdd(existingPaths, newPaths []string) ([]string, []string) {
	existing := make(map[string]bool, len(existingPaths))
	reloadPaths := append([]string(nil), existingPaths...)
	for _, p := range existingPaths {
		existing[p] = true
	}

	var toAdd []string
	for _, p := range newPaths {
		if existing[p] {
			continue
		}
		toAdd = append(toAdd, p)
		reloadPaths = append(reloadPaths, p)
		existing[p] = true
	}

	return toAdd, reloadPaths
}

func desktopSecretPaths(agentPath string, additional []string) []string {
	var paths []string
	if agentPath != "" {
		paths = append(paths, agentPath)
	}
	_, paths = secretPathsAfterAdd(paths, additional)
	return paths
}

// createSecretPaths keeps operator agent credentials out of customer desktops.
// The SaaS worker supplies no agent secret, even if its local config has one.
func createSecretPaths(agentPath string, additional []string, saasMode bool) []string {
	if !saasMode {
		return desktopSecretPaths(agentPath, additional)
	}
	filtered := make([]string, 0, len(additional))
	for _, path := range additional {
		if path != agentPath || agentPath == "" {
			filtered = append(filtered, path)
		}
	}
	return desktopSecretPaths("", filtered)
}

// trackedSecretPaths orders only explicitly registered paths. It never opts a
// legacy desktop into an agent secret merely because the local config has one.
func trackedSecretPaths(agentPath string, paths []string) []string {
	if agentPath != "" && containsString(paths, agentPath) {
		return desktopSecretPaths(agentPath, paths)
	}
	return append([]string(nil), paths...)
}

// runtimeSecretPaths preserves the fleet's single tracked path list while
// separating the bridge-only agent source from desktop-wide environment
// sources. The configured agent secret is active only when the desktop already
// tracks it, so reload does not opt legacy desktops into new credentials.
func runtimeSecretPaths(agentPath string, paths []string) (string, []string) {
	desktopPaths := make([]string, 0, len(paths))
	trackedAgentPath := ""
	for _, path := range paths {
		if agentPath != "" && path == agentPath {
			trackedAgentPath = agentPath
			continue
		}
		desktopPaths = append(desktopPaths, path)
	}
	return trackedAgentPath, desktopPaths
}

// A minimal config leaves the remote agent credentials intact. Keep their
// tracked source out of desktop-wide environment secrets during that reload.
func reloadSecretPaths(d *store.Desktop, configuredPath string, paths []string) (string, []string, bool) {
	selectedPath := configuredPath
	if selectedPath == "" || !containsString(paths, selectedPath) {
		selectedPath = statusAgentSecretPath(d, "")
	}
	agentPath, desktopPaths := runtimeSecretPaths(selectedPath, paths)
	replaceAgent := configuredPath != "" && agentPath == configuredPath
	return agentPath, desktopPaths, replaceAgent
}

func explicitReloadSecretPaths(d *store.Desktop, configuredPath string, paths []string) (string, []string, bool) {
	agentPath, desktopPaths, _ := reloadSecretPaths(d, configuredPath, paths)
	return agentPath, desktopPaths, agentPath != ""
}

func removeSecretReloadPaths(d *store.Desktop, configuredPath string, remainingPaths, removedPaths []string) (string, []string, bool) {
	agentPath, desktopPaths, replaceAgent := reloadSecretPaths(d, configuredPath, remainingPaths)
	activePath := statusAgentSecretPath(d, "")
	if activePath != "" && containsString(removedPaths, activePath) || configuredPath != "" && containsString(removedPaths, configuredPath) {
		replaceAgent = true
	}
	return agentPath, desktopPaths, replaceAgent
}

func runtimeDesktopSecretPaths(agentPath string, paths []string) []string {
	_, desktopPaths := runtimeSecretPaths(agentPath, paths)
	return desktopPaths
}

func secretPathsAfterRemove(existingPaths, removePaths []string) ([]string, []string) {
	removeRequested := make(map[string]bool, len(removePaths))
	for _, p := range removePaths {
		removeRequested[p] = true
	}

	removed := make(map[string]bool, len(removePaths))
	var toRemove []string
	var remainingPaths []string
	for _, p := range existingPaths {
		if removeRequested[p] {
			if !removed[p] {
				toRemove = append(toRemove, p)
				removed[p] = true
			}
			continue
		}
		remainingPaths = append(remainingPaths, p)
	}

	return toRemove, remainingPaths
}

// buildSecretsReloadScript embeds the same transactional rotation path for
// reload, add and remove. Only non-secret metadata is included in the command.
func buildSecretsReloadScript(agentSecretPath string, desktopSecretPaths []string, region string, replaceAgent bool) string {
	if desktopSecretPaths == nil {
		desktopSecretPaths = []string{}
	}
	// This anonymous request contains only strings and string slices, which
	// cannot fail JSON encoding. Revisit error handling if its shape changes.
	request, _ := json.Marshal(struct {
		AgentPath    string   `json:"agent_path"`
		Paths        []string `json:"paths"`
		Region       string   `json:"region"`
		ReplaceAgent bool     `json:"replace_agent"`
	}{agentSecretPath, desktopSecretPaths, region, replaceAgent})
	return "set -euo pipefail\npython3 - '" + base64.StdEncoding.EncodeToString(request) + "' <<'DESKTOPCTL_ROTATE_PY'\n" + secretsReloadPython + "\nDESKTOPCTL_ROTATE_PY\n"
}

//go:embed scripts/reload-secrets.py
var secretsReloadPython string

func buildSecretsRemoveReloadScript(agentSecretPath string, desktopSecretPaths []string, region string, replaceAgent bool) string {
	return buildSecretsReloadScript(agentSecretPath, desktopSecretPaths, region, replaceAgent)
}

func buildSecretsClearScript(replaceAgent bool) string {
	return buildSecretsReloadScript("", nil, "", replaceAgent)
}
