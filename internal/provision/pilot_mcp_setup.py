#!/usr/bin/env python3
"""Install the shared Pilot MCP registration in both Codex homes and Claude."""

import argparse
import json
import os
import pathlib
import re
import tempfile
import tomllib

PILOT_PACKAGE = "@everydaydevopsio/pilot@0.7.1"
PILOT_CODEX = (
    '[mcp_servers.pilot]\n'
    'command = "npx"\n'
    f'args = ["-y", "{PILOT_PACKAGE}"]\n'
    'env = { DISPLAY = ":1", PILOT_HEADLESS = "false" }\n'
    'startup_timeout_sec = 60\n'
    'required = true\n'
    'default_tools_approval_mode = "approve"\n'
)
PILOT_CLAUDE = {
    "command": "npx",
    "args": ["-y", PILOT_PACKAGE],
    "env": {"DISPLAY": ":1", "PILOT_HEADLESS": "false"},
}
PILOT_PERMISSION = "mcp__pilot__*"
TABLE = re.compile(r"^\s*\[([^\]]+)\]\s*(?:#.*)?$")


def safe_path(path: pathlib.Path) -> None:
    if path.is_symlink() or any(parent.is_symlink() for parent in path.parents):
        raise RuntimeError(f"refusing symlinked configuration path: {path}")


def write_private(path: pathlib.Path, content: str) -> bool:
    safe_path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    if path.exists() and path.read_text(encoding="utf-8") == content:
        return False
    fd, temporary = tempfile.mkstemp(prefix=f".{path.name}.", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            output.write(content)
            output.flush()
            os.fsync(output.fileno())
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
    return True


def codex_config(path: pathlib.Path, status: bool) -> bool:
    safe_path(path)
    original = path.read_text(encoding="utf-8") if path.exists() else ""
    parsed = tomllib.loads(original)
    pilot = parsed.get("mcp_servers", {}).get("pilot")
    if status:
        return pilot == tomllib.loads(PILOT_CODEX)["mcp_servers"]["pilot"]

    lines = original.splitlines(keepends=True)
    kept = []
    skipping = False
    for line in lines:
        match = TABLE.match(line)
        if match:
            table = match.group(1).replace('"', "").replace("'", "")
            skipping = table == "mcp_servers.pilot" or table.startswith("mcp_servers.pilot.")
        if not skipping:
            kept.append(line)
    updated = "".join(kept).rstrip("\n") + "\n\n" + PILOT_CODEX
    tomllib.loads(updated)
    return write_private(path, updated)


def json_config(path: pathlib.Path, status: bool, *, settings: bool) -> bool:
    safe_path(path)
    original = path.read_text(encoding="utf-8") if path.exists() else "{}"
    config = json.loads(original)
    if not isinstance(config, dict):
        raise ValueError(f"{path} must contain a JSON object")
    if settings:
        permissions = config.setdefault("permissions", {})
        allowed = permissions.setdefault("allow", [])
        if not isinstance(allowed, list):
            raise ValueError("permissions.allow must be a list")
        if status:
            return PILOT_PERMISSION in allowed
        if PILOT_PERMISSION not in allowed:
            allowed.append(PILOT_PERMISSION)
    else:
        servers = config.setdefault("mcpServers", {})
        if not isinstance(servers, dict):
            raise ValueError("mcpServers must be an object")
        if status:
            return servers.get("pilot") == PILOT_CLAUDE
        servers["pilot"] = PILOT_CLAUDE
    return write_private(path, json.dumps(config, indent=2, ensure_ascii=False) + "\n")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--home", type=pathlib.Path, default=pathlib.Path.home())
    parser.add_argument("--status", action="store_true")
    args = parser.parse_args()
    home = args.home
    paths = (
        home / ".codex/config.toml",
        home / ".config/bridgectl/codex-home/config.toml",
        home / ".claude.json",
        home / ".claude/settings.json",
    )
    results = (
        codex_config(paths[0], args.status),
        codex_config(paths[1], args.status),
        json_config(paths[2], args.status, settings=False),
        json_config(paths[3], args.status, settings=True),
    )
    if args.status:
        if not all(results):
            raise SystemExit("Pilot MCP is not configured and approved in all agent homes")
        print("Pilot MCP configured and approved in both Codex homes and Claude")
    else:
        print("Pilot MCP updated" if any(results) else "Pilot MCP already configured")


if __name__ == "__main__":
    main()
