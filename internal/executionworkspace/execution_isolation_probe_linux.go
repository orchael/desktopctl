package executionworkspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
)

var ErrIsolationProbe = errors.New("execution run identity isolation could not be verified")

// ProbeRunIsolation tests the configured run identity from the trusted host
// boundary. No shell output or provider credential is returned.
func ProbeRunIsolation(ctx context.Context) error {
	if os.Geteuid() != 0 || privateRootMarker("/run/desktopctl/execution-isolation-prepared") != nil {
		return ErrIsolationProbe
	}
	account, err := user.Lookup("desktop-execution")
	if err != nil || account.Uid == "0" {
		return ErrIsolationProbe
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid < 1 {
		return ErrIsolationProbe
	}
	groups, err := account.GroupIds()
	if err != nil || len(groups) != 1 || groups[0] != account.Gid {
		return ErrIsolationProbe
	}
	return runIsolationChecks(ctx, account.Uid, account.Gid, func(ctx context.Context, path string, args ...string) (string, error) {
		command := exec.CommandContext(ctx, path, args...) //nolint:gosec
		command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LC_ALL=C"}
		output, err := command.CombinedOutput()
		return string(output), err
	})
}

func runIsolationChecks(ctx context.Context, uid, gid string, command func(context.Context, string, ...string) (string, error)) error {
	// Confirm the actual kernel filter before probing both metadata addresses.
	for _, check := range []struct{ path, ip string }{
		{"/usr/sbin/iptables", "169.254.169.254/32"},
		{"/usr/sbin/ip6tables", "fd00:ec2::254/128"},
	} {
		if _, err := command(ctx, check.path, "-w", "-C", "OUTPUT", "-m", "owner", "--uid-owner", uid, "-d", check.ip, "-j", "REJECT"); err != nil {
			return ErrIsolationProbe
		}
	}
	if output, err := command(ctx, "/usr/bin/sudo", "-n", "-l", "-U", "desktop-execution"); err == nil ||
		!strings.Contains(output, "not allowed to run sudo") {
		return ErrIsolationProbe
	}
	// Deliberately run this under the actual UID without a metadata proxy.
	// Missing commands or attempts to access host paths fail the whole probe.
	const script = `
set -eu
[ "$(/usr/bin/id -u)" = "$1" ]
[ "$(/usr/bin/id -g)" = "$2" ]
[ -x /usr/bin/curl ]
for path in /run/desktopctl /var/lib/desktopctl/execution-git /etc/desktopctl/execution-bootstrap.json /etc/desktopctl/execution-authority.json /root /home/ubuntu; do
  [ ! -r "$path" ]
  [ ! -x "$path" ]
done
for ip in http://169.254.169.254/latest/meta-data/ 'http://[fd00:ec2::254]/latest/meta-data/'; do
  code=0
  /usr/bin/curl --noproxy '*' -sS --connect-timeout 2 --max-time 3 "$ip" >/dev/null 2>&1 || code=$?
  case "$code" in 7|28) ;; *) exit 1 ;; esac
done
printf 'isolated'
`
	result, err := command(ctx, "/usr/sbin/runuser", "-u", "desktop-execution", "--", "/bin/sh", "-c", script, "probe", uid, gid)
	if err != nil || result != "isolated" {
		return ErrIsolationProbe
	}
	return nil
}
