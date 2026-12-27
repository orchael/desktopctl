#!/usr/bin/env python3
"""Install the shared Pilot MCP registration in both Codex homes and Claude."""

import argparse
import copy
import json
import os
import pathlib
import re
import shutil
import subprocess
import tempfile
try:
    import tomllib
except ModuleNotFoundError:
    import tomli as tomllib

PILOT_PACKAGE = "@everydaydevopsio/pilot@0.7.1"
PILOT_BIN = pathlib.Path("/opt/desktopctl/pilot/node_modules/.bin/pilot")
LAUNCHER = "/usr/local/bin/desktopctl-pilot-mcp-setup"
PILOT_CODEX = (
    '[mcp_servers.pilot]\n'
    f'command = "{LAUNCHER}"\n'
    'args = ["--launch"]\n'
    'env = { PILOT_HEADLESS = "false" }\n'
    'startup_timeout_sec = 60\n'
    'default_tools_approval_mode = "approve"\n'
)
PILOT_CLAUDE = {
    "command": LAUNCHER,
    "args": ["--launch"],
    "env": {"PILOT_HEADLESS": "false"},
}
PILOT_PERMISSION = "mcp__pilot__*"


def unrelated_settings(config: dict) -> dict:
    other = copy.deepcopy(config)
    servers = other.get("mcp_servers")
    if isinstance(servers, dict):
        servers.pop("pilot", None)
        if not servers:
            other.pop("mcp_servers")
    return other


def run_codex(args: list[str], env: dict[str, str], path: pathlib.Path) -> None:
    try:
        subprocess.run(args, env=env, check=True, capture_output=True, text=True, timeout=30)
    except subprocess.CalledProcessError as error:
        detail = (error.stderr or error.stdout or "no diagnostic").strip()[-2000:]
        raise RuntimeError(f"Codex MCP setup failed for {path}: {detail}") from error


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
    expected = tomllib.loads(PILOT_CODEX)["mcp_servers"]["pilot"]
    if status:
        return pilot == expected
    if pilot == expected:
        return False

    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    with tempfile.TemporaryDirectory(prefix=".pilot-mcp-", dir=path.parent) as work:
        staged = pathlib.Path(work) / "config.toml"
        if path.exists():
            shutil.copyfile(path, staged)
        env = os.environ.copy()
        env["CODEX_HOME"] = work
        if pilot is not None:
            run_codex(["codex", "mcp", "remove", "pilot"], env, path)
        run_codex(["codex", "mcp", "add", "--env", "PILOT_HEADLESS=false", "pilot", "--",
                   LAUNCHER, "--launch"], env, path)
        generated = staged.read_text(encoding="utf-8")

    header = "[mcp_servers.pilot]\n"
    inline = (f'pilot = {{ command = "{LAUNCHER}", args = ["--launch"], '
              'env = { PILOT_HEADLESS = "false" } }')
    candidates = []
    for marker, suffix in (
        (header, 'startup_timeout_sec = 60\n'
                 'default_tools_approval_mode = "approve"\n'),
        (inline, ', startup_timeout_sec = 60, '
                 'default_tools_approval_mode = "approve"'),
    ):
        offset = 0
        while (start := generated.find(marker, offset)) >= 0:
            if marker == header:
                insert_at = start + len(marker)
            else:
                insert_at = start + len(marker) - 2
            candidates.append(generated[:insert_at] + suffix + generated[insert_at:])
            offset = start + len(marker)
    for updated in candidates:
        try:
            after = tomllib.loads(updated)
        except tomllib.TOMLDecodeError:
            continue
        if (after.get("mcp_servers", {}).get("pilot") == expected
                and unrelated_settings(parsed) == unrelated_settings(after)):
            return write_private(path, updated)
    raise ValueError(f"Codex wrote an unexpected MCP configuration in {path}")


def launch(detector: pathlib.Path = pathlib.Path("/usr/local/bin/bridgectl-detect-display")) -> None:
    if not os.environ.get("DISPLAY"):
        if detector.is_file():
            subprocess.run([str(detector)], check=True)
            display_file = pathlib.Path.home() / ".config/bridgectl/display.env"
            display = display_file.read_text(encoding="utf-8").strip()
            if not re.fullmatch(r"DISPLAY=:[0-9]+", display):
                raise ValueError("display detector returned an invalid DISPLAY")
            os.environ["DISPLAY"] = display.removeprefix("DISPLAY=")
        else:
            os.environ["DISPLAY"] = ":1"
    os.environ.setdefault("PILOT_HEADLESS", "false")
    if PILOT_BIN.is_file():
        os.execv(str(PILOT_BIN), [str(PILOT_BIN)])
    os.execvp("npx", ["npx", "-y", PILOT_PACKAGE])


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
    parser.add_argument("--launch", action="store_true")
    args = parser.parse_args()
    if args.launch:
        launch()
        return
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
