#!/bin/sh
# Prepare an execution-only host. No credentials are retrieved here.
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
run_user=desktop-execution
runtime=/run/desktopctl
install -d -o root -g root -m 0700 "$runtime"
rm -f "$runtime/execution-isolation-prepared"
if ! id "$run_user" >/dev/null 2>&1; then
  useradd --system --user-group --create-home --shell /usr/sbin/nologin "$run_user"
fi
run_uid=$(id -u "$run_user")
run_gid=$(id -g "$run_user")
[ "$run_uid" -gt 0 ]
[ "$(id -G "$run_user")" = "$run_gid" ]
passwd -l "$run_user" >/dev/null
if [ -d /home/ubuntu ]; then chmod 0700 /home/ubuntu; fi
sudo -l -U "$run_user" >/dev/null 2>&1 && exit 1
# Install both rules ahead of any existing outbound accepts. Kernel filtering
# remains in effect outside the systemd unit as well as within it.
iptables -w -I OUTPUT 1 -m owner --uid-owner "$run_uid" -d 169.254.169.254/32 -j REJECT
ip6tables -w -I OUTPUT 1 -m owner --uid-owner "$run_uid" -d fd00:ec2::254/128 -j REJECT
iptables -w -C OUTPUT -m owner --uid-owner "$run_uid" -d 169.254.169.254/32 -j REJECT
ip6tables -w -C OUTPUT -m owner --uid-owner "$run_uid" -d fd00:ec2::254/128 -j REJECT
for url in http://169.254.169.254/latest/meta-data/ 'http://[fd00:ec2::254]/latest/meta-data/'; do
  if runuser -u "$run_user" -- /usr/bin/curl --noproxy '*' -sS --connect-timeout 2 --max-time 3 "$url" >/dev/null 2>&1; then
    exit 1
  fi
done
install -d -o root -g root -m 0700 /var/lib/desktopctl/execution-git /var/lib/desktopctl/execution-git/ledger /var/lib/desktopctl/execution-git/staging /var/lib/desktopctl/execution-git/receipt-keys
install -d -o root -g root -m 0711 /var/lib/desktopctl/execution
# Match the GitHub Ed25519 host key pinned by the desktop image.
umask 077
printf '%s\n' 'github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl' > /var/lib/desktopctl/execution-git/staging/github_known_hosts
install -d -o "$run_uid" -g "$run_gid" -m 0700 /var/lib/desktopctl/execution-work
# This marker records local setup only. The trusted verifier must still
# attest the actual launched run process and the privileged broker.
install -o root -g root -m 0400 /dev/null "$runtime/execution-isolation-prepared"
