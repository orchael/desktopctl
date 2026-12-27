package executionworkspace

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// CodexProviderAdapter runs the lease-private Bridge HTTP adapter and its
// isolated work process, and returns only after they stop. The socket path
// contains no credentials. It must not be shared outside this run.
type CodexProviderAdapter func(ctx context.Context, unixSocket string) error

type ExecutionSecretsForRegion func(context.Context, string) (ExecutionSecrets, error)

// RunFreshExecutionProvider is the privileged entry point for a prepared
// execution-v1 workspace. The shared fence must hold the whole session and
// cancel the held context on expiry, release, or uncertainty. The Git fence
// only authorizes Git operations and cannot supply this dependency.
func RunFreshExecutionProvider(ctx context.Context, binding CodexProviderBinding, fence CodexProviderFence,
	adapter CodexProviderAdapter, clientForRegion ExecutionSecretsForRegion) error {
	if os.Geteuid() != 0 || fence == nil || adapter == nil || clientForRegion == nil || !isCodexRunUID(binding.RunUID) {
		return ErrBridgeWorkUnavailable
	}
	config, err := readRootPrivateFile("/etc/desktopctl/execution-bootstrap.json")
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	return runFreshExecutionProvider(ctx, "/run", codexProviderRelay{
		capability: providerCapability{workspaceRoot: HostWorkspaceRoot, hostConfig: config},
		binding:    binding, fence: fence,
	}, adapter, clientForRegion, func(path string) error {
		return os.Chown(path, int(binding.RunUID), 0)
	})
}

func runFreshExecutionProvider(ctx context.Context, socketRoot string, r codexProviderRelay,
	adapter CodexProviderAdapter, clientForRegion ExecutionSecretsForRegion, setSocketOwner func(string) error) error {
	if !r.valid() || adapter == nil || clientForRegion == nil || setSocketOwner == nil || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	cfg, err := parseExecutionHostConfig(r.capability.hostConfig)
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	ran, finished := false, false
	err = r.fence(ctx, r.binding, func(held context.Context) error {
		if ran || held.Err() != nil || ctx.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		ran = true
		session, cancel := context.WithCancel(held)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		client, clientErr := clientForRegion(session, cfg.Region)
		if clientErr != nil || client == nil {
			return ErrBridgeWorkUnavailable
		}
		r.capability.secrets = client

		// Per-request work inherits the already-held authority from the
		// listener's base context. Never take a nested remote reservation.
		r.fence = func(request context.Context, exact CodexProviderBinding, effect func(context.Context) error) error {
			if exact != r.binding || session.Err() != nil || request.Err() != nil {
				return ErrFence
			}
			return effect(request)
		}
		if r.verifyInference(session) != nil || session.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		if err := runCodexProviderAdapter(session, socketRoot, r, adapter, setSocketOwner); err != nil || session.Err() != nil {
			return ErrBridgeWorkUnavailable
		}
		finished = true
		return nil
	})
	if err != nil || !finished || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}

func runCodexProviderAdapter(ctx context.Context, root string, r codexProviderRelay,
	adapter CodexProviderAdapter, setSocketOwner func(string) error) (err error) {
	dir, err := os.MkdirTemp(root, "desktopctl-provider-"+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	defer func() {
		if cleanup := os.Remove(dir); cleanup != nil {
			err = ErrBridgeWorkUnavailable
		}
	}()
	path := filepath.Join(dir, "responses.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return ErrBridgeWorkUnavailable
	}
	defer func() {
		_ = listener.Close()
		if cleanup := os.Remove(path); cleanup != nil && !errors.Is(cleanup, os.ErrNotExist) {
			err = ErrBridgeWorkUnavailable
		}
	}()
	// Publish only after directory and socket permissions are final. The
	// run user can connect but cannot replace a path in the root-owned dir.
	if os.Chmod(path, 0600) != nil || setSocketOwner(path) != nil || ctx.Err() != nil ||
		os.Chmod(dir, 0711) != nil {
		return ErrBridgeWorkUnavailable
	}

	session, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := r.serve(session, listener)
		cancel()
		done <- err
	}()
	adapterErr := adapter(session, path)
	cancel()
	if serveErr := <-done; adapterErr != nil || serveErr != nil || ctx.Err() != nil {
		return ErrBridgeWorkUnavailable
	}
	return nil
}
