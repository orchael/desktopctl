#!/usr/bin/env python3
"""Register the public Bridge MCP endpoint for the desktop user's agents."""

import argparse
import json
import os
import pathlib
import tempfile
import tomllib

NAME = "orchael-bridge"
URLS = {
    "dev": "https://bridge.orchael.dev/mcp",
    "prod": "https://bridge.orchael.com/mcp",
}


def safe_path(path: pathlib.Path) -> None:
    if path.is_symlink() or any(parent.is_symlink() for parent in path.parents):
        raise ValueError(f"refusing symlinked configuration path: {path}")


def codex_config(path: pathlib.Path, url: str, status: bool) -> bool:
    safe_path(path)
    original_text = path.read_text(encoding="utf-8") if path.exists() else ""
    data = tomllib.loads(original_text)
    servers = data.get("mcp_servers", {})
    if not isinstance(servers, dict):
        raise ValueError(f"mcp_servers must be a table in {path}")
    current = servers.get(NAME)
    if current is not None:
        if not isinstance(current, dict) or current.get("url") != url or current.get("enabled") is False:
            raise ValueError(f"{NAME} already has a different configuration in {path}")
    store = data.get("mcp_oauth_credentials_store")
    if store is not None and store != "file":
        raise ValueError(f"mcp_oauth_credentials_store must be file in {path}")
    if status:
        return current is not None and store == "file"
    if current is not None and store == "file":
        return True
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    # Append a table only after parsing the existing file. Inline mcp_servers
    # maps cannot accept a child table, so fail without rewriting user settings.
    if current is None and "mcp_servers" in data and "mcp_servers =" in original_text:
        raise ValueError(f"inline mcp_servers must be migrated before adding {NAME} in {path}")
    updated_text = original_text
    if store is None:
        lines = updated_text.splitlines(keepends=True)
        first_table = next((i for i, line in enumerate(lines) if line.lstrip().startswith("[")), len(lines))
        if first_table == len(lines) and lines and not lines[-1].endswith("\n"):
            lines[-1] += "\n"
        lines.insert(first_table, 'mcp_oauth_credentials_store = "file"\n')
        updated_text = "".join(lines)
    if current is None:
        updated_text = updated_text.rstrip("\n") + f'\n\n[mcp_servers.{NAME}]\nurl = "{url}"\n'
    updated = tomllib.loads(updated_text)
    updated_servers = dict(updated.get("mcp_servers", {}))
    if current is None and updated_servers.pop(NAME, None) != {"url": url}:
        raise ValueError(f"unexpected Bridge MCP entry in {path}")
    updated = dict(updated)
    if current is None:
        if updated_servers:
            updated["mcp_servers"] = updated_servers
        else:
            updated.pop("mcp_servers", None)
    if store is None:
        updated.pop("mcp_oauth_credentials_store", None)
    original = dict(data)
    if not servers:
        original.pop("mcp_servers", None)
    if updated != original:
        raise ValueError(f"Bridge MCP setup changed unrelated settings in {path}")
    if path.exists() and path.read_text(encoding="utf-8") != original_text:
        raise ValueError(f"Codex configuration changed during setup: {path}")
    fd, temporary = tempfile.mkstemp(prefix=".config.toml.", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            output.write(updated_text)
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
    return True


def claude_config(path: pathlib.Path, url: str, status: bool) -> bool:
    safe_path(path)
    original_text = path.read_text(encoding="utf-8") if path.exists() else None
    data = json.loads(original_text) if original_text is not None else {}
    if not isinstance(data, dict):
        raise ValueError(f"{path} must contain a JSON object")
    servers = data.setdefault("mcpServers", {})
    if not isinstance(servers, dict):
        raise ValueError(f"mcpServers must be an object in {path}")
    current = servers.get(NAME)
    expected = {"type": "http", "url": url}
    if current is not None:
        if not isinstance(current, dict) or current.get("type") != "http" or current.get("url") != url:
            raise ValueError(f"{NAME} already has a different configuration in {path}")
        return True
    if status:
        return False
    servers[NAME] = expected
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix=".claude.json.", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            json.dump(data, output, indent=2, ensure_ascii=False)
            output.write("\n")
        os.chmod(temporary, 0o600)
        if (path.read_text(encoding="utf-8") if path.exists() else None) != original_text:
            raise ValueError(f"Claude configuration changed during setup: {path}")
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)
    return True


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--home", type=pathlib.Path, default=pathlib.Path.home())
    parser.add_argument("--environment", choices=URLS, required=True)
    parser.add_argument("--status", action="store_true")
    args = parser.parse_args()
    url = URLS[args.environment]
    home = args.home
    results = [
        codex_config(home / ".codex/config.toml", url, args.status),
        codex_config(home / ".config/bridgectl/codex-home/config.toml", url, args.status),
        claude_config(home / ".claude.json", url, args.status),
    ]
    if not all(results):
        raise SystemExit("Bridge MCP is not configured in all agent homes")
    print(f"Bridge MCP configured in both Codex homes and Claude ({args.environment})")


if __name__ == "__main__":
    main()
