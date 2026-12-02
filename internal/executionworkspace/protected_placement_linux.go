package executionworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const bridgeRunExecutable = "/usr/bin/bridgectl"

var errProtectedPlacement = errors.New("protected Bridge process placement unavailable")

// ProtectedRunBinding is supplied by the privileged launcher. The gate must
// validate the exact workspace and the Desktops hold for this start attempt.
type ProtectedRunBinding struct {
	Workspace     Request
	WorkspaceID   string
	EffectID      string
	SessionID     string
	AttemptID     string
	PayloadSHA256 string
}

// ProtectedStartGate must call the effect at most once, synchronously, inside
// the protected local lease gate, with a bounded live context. A signed
// Desktops hold alone does not implement this interface.
type ProtectedStartGate func(context.Context, ProtectedRunBinding, func(context.Context) error) error

// PlacedBridgeRun identifies the process and its leaf for the protected
// launcher. Waiting on the leader does not prove that its descendants stopped.
type PlacedBridgeRun struct {
	Leader     *exec.Cmd
	CgroupPath string
}

// PlaceProtectedBridgeRun has no production caller until the shared local
// gate, private provider adapter and termination verifier are available. It
// never falls back to starting first and moving the process later.
func PlaceProtectedBridgeRun(ctx context.Context, binding ProtectedRunBinding, args []string, gate ProtectedStartGate) (*PlacedBridgeRun, error) {
	args = append([]string{}, args...)
	if gate == nil || ctx.Err() != nil || !validProtectedRunBinding(binding) ||
		protectedBridgePayload(args) != binding.PayloadSHA256 || os.Geteuid() != 0 {
		return nil, errProtectedPlacement
	}
	nnp, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0)
	if err != nil || nnp != 1 || ProbeBrokerCgroup() != nil || !protectedCgroupPath(bridgeRunExecutable, unix.S_IFREG) {
		return nil, errProtectedPlacement
	}
	account, err := user.Lookup("desktop-execution")
	if err != nil {
		return nil, errProtectedPlacement
	}
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)
	groups, groupsErr := account.GroupIds()
	if uidErr != nil || gidErr != nil || uid == 0 || gid == 0 || groupsErr != nil || len(groups) != 1 || groups[0] != account.Gid {
		return nil, errProtectedPlacement
	}
	var placed *PlacedBridgeRun
	called := false
	err = gate(ctx, binding, func(held context.Context) error {
		if called || !protectedPlacementCurrent(ctx, held) {
			return errProtectedPlacement
		}
		called = true
		w := binding.Workspace
		state, err := Apply(held, HostWorkspaceRoot, "status", Request{LeaseID: w.LeaseID, Generation: w.Generation}, nil)
		if err != nil || state.State != "ready" || state.Request != w {
			return errProtectedPlacement
		}
		parent := "/sys/fs/cgroup" + brokerCgroup
		leaf := fmt.Sprintf("run-%s-%d-%s", w.LeaseID, w.Generation, binding.AttemptID)
		fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			return errProtectedPlacement
		}
		defer func() { _ = unix.Close(fd) }()
		if !protectedPlacementCurrent(ctx, held) || unix.Mkdirat(fd, leaf, 0700) != nil {
			return errProtectedPlacement
		}
		// A pre-existing leaf or uncertain failure stays reserved. The
		// launcher must reconcile its journal before any cleanup.
		placed = &PlacedBridgeRun{CgroupPath: filepath.Join(parent, leaf)}
		child, err := unix.Openat(fd, leaf, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			return errProtectedPlacement
		}
		defer func() { _ = unix.Close(child) }()
		var stat unix.Stat_t
		var fs unix.Statfs_t
		if unix.Fstat(child, &stat) != nil || stat.Uid != 0 || stat.Mode&0022 != 0 ||
			unix.Fstatfs(child, &fs) != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC ||
			!protectedPlacementCurrent(ctx, held) {
			return errProtectedPlacement
		}
		cmd := atomicBridgeCommand(args, workspaceGitPath(HostWorkspaceRoot, w), int(child), uint32(uid), uint32(gid))
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("%w: atomic clone: %w", errProtectedPlacement, err)
		}
		placed.Leader = cmd
		if !protectedPlacementCurrent(ctx, held) {
			return errProtectedPlacement
		}
		return nil
	})
	if err != nil || placed == nil || placed.Leader == nil || ctx.Err() != nil {
		if err == nil {
			err = errProtectedPlacement
		}
		return placed, err
	}
	return placed, nil
}

func validProtectedRunBinding(binding ProtectedRunBinding) bool {
	w := binding.Workspace
	return leasePattern.MatchString(w.LeaseID) && w.Generation > 0 &&
		leasePattern.MatchString(binding.WorkspaceID) && binding.WorkspaceID != w.LeaseID &&
		leasePattern.MatchString(binding.AttemptID) && leasePattern.MatchString(binding.EffectID) &&
		leasePattern.MatchString(binding.SessionID) && bundleDigest.MatchString(binding.PayloadSHA256) &&
		repoPattern.MatchString(w.Repository) &&
		revisionPattern.MatchString(w.BaseRevision)
}

func protectedPlacementCurrent(parent, held context.Context) bool {
	deadline, bounded := held.Deadline()
	return bounded && time.Until(deadline) <= 5*time.Second && parent.Err() == nil && held.Err() == nil
}

func protectedBridgePayload(args []string) string {
	payload, err := json.Marshal(struct {
		Version int      `json:"version"`
		Argv    []string `json:"argv"`
	}{Version: 1, Argv: args})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

func atomicBridgeCommand(args []string, workspace string, fd int, uid, gid uint32) *exec.Cmd {
	cmd := exec.Command(bridgeRunExecutable, args...)
	cmd.Dir = workspace
	cmd.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/var/lib/desktopctl/execution-work",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		UseCgroupFD: true, CgroupFD: fd,
		Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}},
	}
	return cmd
}
