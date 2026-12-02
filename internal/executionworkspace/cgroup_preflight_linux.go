package executionworkspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const brokerCgroup = "/system.slice/desktopctl-execution-broker.service"
const brokerSupervisor = brokerCgroup + "/supervisor"

var errBrokerCgroup = errors.New("execution broker requires a protected delegated cgroup v2 subtree")

// ProbeBrokerCgroup tests only the broker's systemd-owned subtree. It never
// moves, starts or kills a process and does not establish runtime containment.
func ProbeBrokerCgroup() error {
	if os.Geteuid() != 0 {
		return errBrokerCgroup
	}
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !brokerCgroupMember(string(membership)) {
		return errBrokerCgroup
	}
	root := "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if unix.Statfs(root, &fs) != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return errBrokerCgroup
	}
	dir := root
	if !protectedCgroupPath(dir, unix.S_IFDIR) {
		return errBrokerCgroup
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(brokerSupervisor, "/"), "/") {
		dir = filepath.Join(dir, part)
		if !protectedCgroupPath(dir, unix.S_IFDIR) {
			return errBrokerCgroup
		}
	}
	parent := filepath.Dir(dir)
	for _, path := range []string{parent, dir} {
		for _, control := range []string{"cgroup.procs", "cgroup.threads", "cgroup.subtree_control"} {
			if !protectedCgroupPath(filepath.Join(path, control), unix.S_IFREG) {
				return errBrokerCgroup
			}
		}
	}
	child, err := os.MkdirTemp(parent, "desktopctl-probe-")
	if err != nil {
		return errBrokerCgroup
	}
	verified := protectedCgroupPath(child, unix.S_IFDIR) &&
		protectedCgroupPath(filepath.Join(child, "cgroup.procs"), unix.S_IFREG) &&
		protectedCgroupPath(filepath.Join(child, "cgroup.threads"), unix.S_IFREG) &&
		protectedCgroupPath(filepath.Join(child, "cgroup.kill"), unix.S_IFREG)
	events, readErr := os.ReadFile(filepath.Join(child, "cgroup.events"))
	if os.Remove(child) != nil || !verified || readErr != nil || !slices.Contains(strings.Split(string(events), "\n"), "populated 0") {
		return errBrokerCgroup
	}
	return nil
}

func brokerCgroupMember(membership string) bool {
	return strings.TrimSpace(membership) == "0::"+brokerSupervisor
}

func protectedCgroupPath(path string, kind uint32) bool {
	var info unix.Stat_t
	return unix.Lstat(path, &info) == nil && info.Uid == 0 &&
		info.Mode&unix.S_IFMT == kind && info.Mode&0022 == 0
}
