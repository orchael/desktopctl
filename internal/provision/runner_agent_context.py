#!/usr/bin/env python3
"""Publish a bounded desktopctl runner briefing without replacing other agent rules."""

import argparse
import os
from pathlib import Path
import shutil
import tempfile


START = "<!-- desktopctl:runner-context begin -->"
END = "<!-- desktopctl:runner-context end -->"
TOOLS = (
    "git", "gh", "rg", "jq", "go", "gofumpt", "golangci-lint", "node",
    "corepack", "pnpm", "npm", "python3", "uv", "brew", "docker",
    "hadolint", "trivy", "aws", "terraform", "tfenv", "pulumi",
    "helm", "kubectl", "gcloud", "ansible", "ansible-lint", "java",
    "flutter", "adb", "android-studio", "code", "google-chrome",
    "tailscale", "tmux", "nvim", "ballast", "bilge", "bridgectl",
    "desktopctl", "desktopctl-doctor",
)


def safe_directory(path: Path) -> None:
    if path.is_symlink() or any(parent.is_symlink() for parent in path.parents):
        raise ValueError(f"refusing symlinked directory: {path}")
    path.mkdir(parents=True, exist_ok=True, mode=0o700)


def replace_block(path: Path, body: str) -> None:
    safe_directory(path.parent)
    if path.is_symlink() or (path.exists() and not path.is_file()):
        raise ValueError(f"refusing non-regular instruction file: {path}")
    existing = path.read_text(encoding="utf-8") if path.exists() else ""
    if existing.count(START) != existing.count(END) or existing.count(START) > 1:
        raise ValueError(f"invalid desktopctl instruction markers: {path}")
    block = f"{START}\n{body.rstrip()}\n{END}"
    if START in existing:
        if existing.index(START) > existing.index(END):
            raise ValueError(f"reversed desktopctl instruction markers: {path}")
        updated = existing[:existing.index(START)] + block + existing[existing.index(END) + len(END):]
    else:
        updated = existing.rstrip() + ("\n\n" if existing.strip() else "") + block + "\n"
    if updated == existing:
        return
    fd, temporary = tempfile.mkstemp(prefix=f".{path.name}.", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            output.write(updated)
            output.flush()
            os.fsync(output.fileno())
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def profile_text(path: Path | None) -> str:
    if path is None:
        return ""
    if path.is_symlink():
        raise ValueError("profile agent context must not be a symlink")
    if not path.exists():
        return ""
    if not path.is_file() or path.stat().st_size > 8192:
        raise ValueError("profile agent context must be a regular file of at most 8 KiB")
    content = path.read_text(encoding="utf-8").strip()
    if START in content or END in content:
        raise ValueError("profile agent context contains reserved desktopctl markers")
    return content


def briefing(workspace: str, profile: str) -> str:
    installed = [(tool, shutil.which(tool)) for tool in TOOLS]
    tools = ", ".join(f"`{tool}` (`{location}`)" for tool, location in installed if location) or "No optional commands detected"
    lines = [
        "## desktopctl runner",
        "",
        f"- Agent workspaces are under `{workspace}/<repository>`. Work from the selected repository and follow its project instructions.",
        "- Bridgectl launches providers from `~/.config/bridgectl/config.yaml`. Its Node provider runtime is under `/opt/bridgectl/node_modules`; verified Codex uses a checksum-pinned native executable under `/opt/desktopctl-verified/codex` when enabled.",
        "- Native Codex uses `~/.codex`; bridgectl Codex uses `~/.config/bridgectl/codex-home`. Settings or MCP registrations in one home do not automatically reach the other.",
        "- Pilot MCP is registered with all its tools approved for Claude and both Codex homes. Use its tools for browser and desktop interaction. Stop its browser when finished so another session can use the shared browser profile.",
        ("- Check runner readiness with `sudo /usr/local/bin/desktopctl-doctor`. "
         if shutil.which("desktopctl-doctor") else "- The image's `desktopctl-doctor` command is unavailable on this runner. ")
        + "If an advertised tool fails, check its local configuration before changing the runtime.",
        "- Credentials are supplied through the desktop environment and provider configuration. Never print, copy, or commit them.",
        f"- Commands detected on this runner (use the shown path if it is not on your session PATH): {tools}.",
    ]
    if profile:
        lines.extend(("", "### Selected profile", "", profile))
    return "\n".join(lines)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--home", type=Path, required=True)
    parser.add_argument("--workspace", required=True)
    parser.add_argument("--profile-context", type=Path)
    args = parser.parse_args()
    if not args.home.is_absolute() or not args.workspace.startswith("/"):
        parser.error("home and workspace must be absolute paths")
    body = briefing(args.workspace.rstrip("/"), profile_text(args.profile_context))
    for path in (
        args.home / ".codex/AGENTS.md",
        args.home / ".config/bridgectl/codex-home/AGENTS.md",
        args.home / ".claude/CLAUDE.md",
    ):
        replace_block(path, body)


if __name__ == "__main__":
    main()
