"""Prepare explicit managed desktop provider settings before the first clone."""

import argparse
import grp
import hashlib
import os
import platform
from pathlib import Path
import re
import socket
import stat
import subprocess
import sys
import tempfile

import yaml
try:
    import tomllib
except ModuleNotFoundError:
    import tomli as tomllib


# Same uncompressed rust-v0.174.0 release digest as bridgectl's peer verifier.
CODEX_SHA = "3ad531ae35b6619a9a6545d8d337aefb6efe9a63c7595da813a2c1e837944c1f"
CODEX = Path("/opt/desktopctl-verified/codex/0.174.0") / CODEX_SHA / "codex"
ASSET = "codex-x86_64-unknown-linux-musl"
URL = f"https://github.com/openai/codex/releases/download/rust-v0.174.0/{ASSET}.tar.gz"
CODEX_ARCHIVE_SHA = "f724403204e9c42ce4d4f7d4a3de15b1d7aadb267cd0dd86e1f8d6e6da54aca1"
HOST = CODEX.with_name("codex-code-mode-host")
HOST_SHA = "97fccc459ee93f9592217edeb50b203165f7a30792d817afbe5759ce159c02b1"
HOST_ASSET = "codex-code-mode-host-x86_64-unknown-linux-musl"
HOST_URL = f"https://github.com/openai/codex/releases/download/rust-v0.174.0/{HOST_ASSET}.tar.gz"
HOST_ARCHIVE_SHA = "9cdd310f36f72e7cab61856a9e21820512235bd41923eab1f86cf73623d11e74"
NODE_SCRIPT = "/opt/bridgectl/node_modules/@openai/codex/bin/codex.js"
CLAUDE = "/opt/bridgectl/node_modules/@anthropic-ai/claude-code/bin/claude.exe"
CONFIG = Path("/home/ubuntu/.config/bridgectl/config.yaml")


def verify_digest(path, expected=None):
    if expected is None:
        expected = CODEX_SHA
    digest = hashlib.sha256()
    with path.open("rb") as binary:
        for block in iter(lambda: binary.read(1024 * 1024), b""):
            digest.update(block)
    if digest.hexdigest() != expected:
        raise ValueError("Codex artifact digest mismatch")


def check_platform():
    if platform.system() != "Linux" or platform.machine() != "x86_64":
        raise ValueError("unsupported Codex platform")
    # SO_PEERPIDFD on Linux amd64. Probe the kernel, not its version string.
    left, right = socket.socketpair()
    with left, right:
        os.close(left.getsockopt(socket.SOL_SOCKET, 77))


def install_artifact(target, asset, url, archive_sha, executable_sha):
    if target.exists() or target.is_symlink():
        check_artifact(target, executable_sha)
        return
    with tempfile.TemporaryDirectory(dir=CODEX.parent) as scratch:
        archive = Path(scratch) / "release.tgz"
        binary = Path(scratch) / asset
        subprocess.run([
            "/usr/bin/curl", "-q", "--fail", "--silent", "--location", "--retry", "2",
            "--max-time", "120", "--max-filesize", "268435456", "--proto", "=https",
            "--proto-redir", "=https", "--output", str(archive), url,
        ], check=True)
        verify_digest(archive, archive_sha)
        with binary.open("xb") as output:
            subprocess.run(["/usr/bin/tar", "-xOzf", str(archive), "--", asset],
                           stdout=output, stderr=subprocess.DEVNULL, check=True)
        verify_digest(binary, executable_sha)
        binary.chmod(0o555)
        os.link(binary, target)


def install_codex():
    check_platform()
    # Root runs only this installer. Never unpack paths or execute downloads.
    for directory in reversed(CODEX.parents):
        directory.mkdir(exist_ok=True, mode=0o755)
        info = directory.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
            raise ValueError("unsafe installation directory")
    install_artifact(CODEX, ASSET, URL, CODEX_ARCHIVE_SHA, CODEX_SHA)
    install_artifact(HOST, HOST_ASSET, HOST_URL, HOST_ARCHIVE_SHA, HOST_SHA)
    check_codex()


def check_artifact(path, digest):
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or stat.S_IMODE(info.st_mode) != 0o555:
        raise ValueError("unsafe Codex executable")
    verify_digest(path, digest)


def check_codex():
    check_artifact(CODEX, CODEX_SHA)
    check_artifact(HOST, HOST_SHA)


def check_configured_codex(path=None):
    config = yaml.safe_load((path or CONFIG).read_text(encoding="utf-8"))
    binary = config["providers"]["codex"]["binary"]
    if binary == str(CODEX):
        check_codex()
        return True
    elif not isinstance(binary, str) or binary.startswith("/opt/desktopctl-verified/"):
        raise ValueError("unexpected verified Codex launcher")
    return False


def check_claude():
    result = subprocess.run([CLAUDE, "--version"], cwd="/home/ubuntu",
                            env={"HOME": "/home/ubuntu", "DISABLE_AUTOUPDATER": "1"},
                            capture_output=True, check=True, timeout=10, text=True)
    version = re.fullmatch(r"v?(\d+)\.(\d+)\.(\d+) \(Claude Code\)", result.stdout.strip())
    if not version or tuple(map(int, version.groups())) < (2, 1, 295):
        raise ValueError("unsupported Claude hooks")


def check_workspace(workspace, home):
    info = workspace.lstat()
    if (not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid()
            or info.st_gid != os.getegid() or info.st_mode & 0o002
            or any(workspace.iterdir()) or (workspace.parent / ".git").exists()):
        raise ValueError("expected an empty managed workspace")
    # Only the operator's own group and the AMI's desktop group can share writes.
    desktop = str(grp.getgrnam("desktop").gr_gid)
    acl = subprocess.check_output(["/usr/bin/getfacl", "-cpn", "--", str(workspace)], text=True)
    for entry in acl.splitlines():
        line = entry.split("#", 1)[0].strip().removeprefix("default:")
        if not line:
            continue
        kind, who, permissions = line.split(":")
        if "w" in permissions and (kind, who) not in {
            ("user", ""), ("group", ""), ("group", desktop), ("mask", "")
        }:
            raise ValueError("unexpected workspace writer")
    # A CLI override must never silently replace a restrictive user policy.
    settings = home / "config.toml"
    if settings.is_symlink() or home.is_symlink():
        raise ValueError("unsafe Codex home")
    if settings.exists():
        parsed = tomllib.loads(settings.read_text(encoding="utf-8"))
        if (parsed.get("sandbox_mode", "workspace-write") != "workspace-write"
                or parsed.get("approval_policy", "on-request") != "on-request"
                or {"sandbox_workspace_write", "approvals_reviewer", "permissions", "default_permissions",
                    "profile", "profiles"} & parsed.keys()):
            return False
    return True


def managed_provider(config, name, edits=False):
    provider = config["providers"][name]
    preset = provider.get("permission_preset", "inherit")
    if (provider.get("transport") or provider.get("stream_json") or provider.get("fallbacks")
            or provider.get("agent", name) != name
            or not (preset == "inherit" or (edits and preset == "edit" and provider.get("agent") == "codex"))):
        raise ValueError("custom provider policy")
    return provider


def configure(path, codex, claude, edits=False):
    info = path.lstat()
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid()
            or info.st_nlink != 1 or stat.S_IMODE(info.st_mode) != 0o600):
        raise ValueError("unsafe provider config")
    config = yaml.safe_load(path.read_text(encoding="utf-8"))
    if config["persistence"]["db_path"] != str(CONFIG.with_name("sessions.db")):
        raise ValueError("managed session store missing")
    if claude:
        provider = managed_provider(config, "claude")
        if provider["binary"] != CLAUDE or provider.get("args"):
            raise ValueError("custom Claude launcher")
        check_claude()
    if not (codex or edits):
        return
    provider = managed_provider(config, "codex", edits)
    stock = provider["binary"] == "/usr/bin/node" and provider.get("args") == [NODE_SCRIPT]
    if not stock and not (codex and provider["binary"] == str(CODEX) and not provider.get("args")):
        raise ValueError("custom Codex launcher")
    updated = dict(provider)
    if edits:
        if config.get("allowed_paths") != ["/workspace"]:
            raise ValueError("Codex edits require only the managed workspace")
        if check_workspace(Path("/workspace"), path.parent / "codex-home"):
            updated.update(agent="codex", permission_preset="edit")
    if codex:
        check_codex()
        updated.update(binary=str(CODEX), args=[])
    if provider == updated:
        return
    config["providers"]["codex"] = updated
    with tempfile.TemporaryDirectory(dir=path.parent) as scratch:
        temporary = Path(scratch) / "config.yaml"
        temporary.write_text(yaml.safe_dump(config, sort_keys=False), encoding="utf-8")
        temporary.chmod(0o600)
        os.replace(temporary, path)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--install-codex", action="store_true")
    parser.add_argument("--check-codex", nargs="?", const=str(CONFIG))
    parser.add_argument("--codex", action="store_true")
    parser.add_argument("--claude", action="store_true")
    parser.add_argument("--workspace-edits", action="store_true")
    args = parser.parse_args()
    selected = args.codex or args.claude or args.workspace_edits
    if args.install_codex and args.check_codex is None and os.geteuid() == 0 and not selected:
        install_codex()
    elif args.check_codex is not None and not args.install_codex and not selected:
        print("verified" if check_configured_codex(Path(args.check_codex)) else "not-configured")
    elif not args.install_codex and args.check_codex is None and os.geteuid() != 0 and selected:
        configure(CONFIG, args.codex, args.claude, args.workspace_edits)
    else:
        parser.error("invalid provisioning mode or account")


if __name__ == "__main__":
    try:
        main()
    except Exception:
        # YAML exception strings can include private config values.
        sys.exit("Provider provisioning failed. Check the managed image, workspace, provider pins and config.")
