#!/usr/bin/env python3
"""Opt-in desktop smoke probes. Output contains only a step name, never agent text."""

import json
import os
from pathlib import Path
import re
import selectors
import shlex
import subprocess
import sys
import time
import uuid

import yaml


def command(args, *, timeout=45):
    result = subprocess.run(args, capture_output=True, timeout=timeout, check=False)
    if result.returncode:
        raise RuntimeError("command failed")
    return result.stdout


def mcp_reply(process, request_id, timeout=60):
    selector = selectors.DefaultSelector()
    selector.register(process.stdout, selectors.EVENT_READ)
    buffer = b""
    deadline = time.monotonic() + timeout
    try:
        while time.monotonic() < deadline:
            for key, _ in selector.select(timeout=1):
                chunk = os.read(key.fileobj.fileno(), 65536)
                if not chunk:
                    raise RuntimeError("Pilot MCP closed its transport")
                buffer += chunk
                if len(buffer) > 1024 * 1024:
                    raise RuntimeError("Pilot MCP response exceeded limit")
                while b"\n" in buffer:
                    line, buffer = buffer.split(b"\n", 1)
                    try:
                        response = json.loads(line)
                    except (ValueError, UnicodeDecodeError):
                        continue
                    if response.get("id") == request_id:
                        if "error" in response:
                            raise RuntimeError("Pilot MCP returned an error")
                        return response.get("result")
        raise RuntimeError("Pilot MCP timed out")
    finally:
        selector.close()


def pilot_tools():
    process = subprocess.Popen(
        ["/usr/local/bin/desktopctl-pilot-mcp-setup", "--launch"],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    try:
        initialize = {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
            "protocolVersion": "2024-11-05", "capabilities": {},
            "clientInfo": {"name": "desktopctl-daily-smoke", "version": "1"}}}
        process.stdin.write((json.dumps(initialize) + "\n").encode())
        process.stdin.flush()
        response = mcp_reply(process, 1)
        if not isinstance(response, dict) or not response.get("serverInfo"):
            raise RuntimeError("Pilot MCP initialization was incomplete")
        process.stdin.write(b'{"jsonrpc":"2.0","method":"notifications/initialized"}\n')
        process.stdin.write(b'{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}\n')
        process.stdin.flush()
        tools = mcp_reply(process, 2)
        if not isinstance(tools, dict) or not isinstance(tools.get("tools"), list) or not tools["tools"]:
            raise RuntimeError("Pilot MCP exposed no tools")
    finally:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


def provider_challenge():
    random = uuid.uuid4().hex
    first, second = "DAILY_SMOKE_" + random[:16], random[16:]
    return ("Reply with only the concatenation of these two strings: " +
            first + " and " + second, first + second)


def bridge_sessions(provider):
    listing = command(["bridgectl", "session", "list"]).decode(errors="replace")
    return {match.group(1): match.group(2) for match in re.finditer(
        r"(?m)^([0-9a-f-]{36})\s+" + re.escape(provider) + r"\s+(\w+)", listing)}


def bridge_provider_session(provider, workspace):
    # Bridge's --no-tty interactive attach exposes terminal control bytes, not
    # a reliable line-oriented challenge channel. Use it only for lifecycle
    # validation. Claude needs the optional agent SDK for structured mode.
    if provider == "codex":
        started = command([
            "bridgectl", "session", "start", str(workspace), "--provider", provider,
            "--mode", "structured", "--no-tty",
        ], timeout=60).decode(errors="replace")
        match = re.search(r"Session ([0-9a-f-]{36}) started in structured mode", started)
        if not match:
            raise RuntimeError("Bridge did not confirm provider session start")
        try:
            if bridge_sessions(provider).get(match.group(1)) != "running":
                raise RuntimeError("Bridge did not list provider session")
        finally:
            command(["bridgectl", "session", "stop", match.group(1)])
        return

    before = set(bridge_sessions(provider))
    process = subprocess.Popen([
        "bridgectl", "session", "start", str(workspace), "--provider", provider,
        "--mode", "interactive", "--no-tty",
    ], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        start_new_session=True)
    created = None
    try:
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            new = {session: status for session, status in bridge_sessions(provider).items()
                   if session not in before}
            if new:
                created, status = next(iter(new.items()))
                if status in ("running", "attached"):
                    return
            if process.poll() is not None:
                raise RuntimeError("Bridge provider attach exited before session was ready")
            time.sleep(1)
        raise RuntimeError("Bridge provider session did not become ready")
    finally:
        try:
            if created:
                command(["bridgectl", "session", "stop", created])
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)


def claude_environment():
    env = os.environ.copy()
    # systemd loads the Bridge base EnvironmentFile first, then the desktop
    # secrets drop-in. Mirror that order so the live challenge uses the token
    # that the Bridge service receives.
    for path in (Path("/home/ubuntu/.config/bridgectl/agents.env"),
                 Path("/home/ubuntu/.config/environment.d/desktop-secrets.conf")):
        if not path.is_file():
            continue
        for line in path.read_text().splitlines():
            try:
                fields = shlex.split(line, comments=True)
            except ValueError as error:
                raise RuntimeError("provider credential file is malformed") from error
            if fields and fields[0].startswith("CLAUDE_CODE_OAUTH_TOKEN="):
                env["CLAUDE_CODE_OAUTH_TOKEN"] = fields[0].split("=", 1)[1]
    if not env.get("CLAUDE_CODE_OAUTH_TOKEN"):
        raise RuntimeError("Claude credential is absent")
    return env


def provider_session(provider, workspace):
    bridge_provider_session(provider, workspace)

    prompt, marker = provider_challenge()
    env = os.environ.copy()
    binary, configured_args = provider_launcher(provider)
    if provider == "codex":
        env["CODEX_HOME"] = "/home/ubuntu/.config/bridgectl/codex-home"
        args = [binary, *configured_args, "exec", "--skip-git-repo-check",
                "-C", str(workspace), prompt]
    else:
        env = claude_environment()
        args = [binary, *configured_args, "--print", prompt]
    result = subprocess.run(args, cwd=workspace, env=env, capture_output=True,
                            timeout=90, check=False)
    if (result.returncode or result.stdout.decode(errors="replace").strip() != marker
            or (provider == "codex" and b"Code Mode is unavailable" in result.stderr)):
        raise RuntimeError("provider did not answer challenge")


def provider_launcher(provider):
    try:
        config = yaml.safe_load(Path("/home/ubuntu/.config/bridgectl/config.yaml").read_text(encoding="utf-8"))
        selected = config["providers"][provider]
        binary, args = selected["binary"], selected.get("args", [])
    except (OSError, ValueError, TypeError, KeyError, yaml.YAMLError) as error:
        raise RuntimeError("provider launcher is unavailable") from error
    if not isinstance(binary, str) or not binary.startswith("/") or not isinstance(args, list) or not all(isinstance(value, str) for value in args):
        raise RuntimeError("provider launcher is invalid")
    return binary, args


def provider_version_command(provider):
    binary, args = provider_launcher(provider)
    return [binary, *args, "--version"]


def main(workspace):
    if not workspace.is_dir() or workspace.parent != Path("/workspace") or not (workspace / ".git").exists():
        raise RuntimeError("workspace is missing or outside the expected mount")
    probes = (
        ("cloud-init", ["test", "-f", "/var/lib/cloud/instance/boot-finished"]),
        ("bridge-service", ["systemctl", "--user", "is-active", "--quiet", "bridgectl"]),
        ("desktop-service", ["systemctl", "is-active", "--quiet", "novnc-desktop"]),
        ("web-service", ["systemctl", "is-active", "--quiet", "desktopctl-web"]),
        ("docker-service", ["systemctl", "is-active", "--quiet", "docker"]),
        ("bridge-version", ["bridgectl", "--version"]),
        ("bridge-doctor", ["bridgectl", "doctor", "--json"]),
        ("bridge-server", ["bridgectl", "server", "status"]),
        ("bridge-sessions", ["bridgectl", "session", "list"]),
        ("codex-version", provider_version_command("codex")),
        ("claude-version", provider_version_command("claude")),
        ("opencode-version", ["/opt/bridgectl/node_modules/.bin/opencode", "--version"]),
        ("pilot-registration", ["desktopctl-pilot-mcp-setup", "--status"]),
        ("git", ["git", "-C", str(workspace), "rev-parse", "--is-inside-work-tree"]),
        ("docker", ["docker", "info", "--format", "{{.ServerVersion}}"]),
        ("node", ["node", "--version"]),
        ("go", ["/usr/local/go/bin/go", "version"]),
        ("python", ["python3", "--version"]),
        ("uv", ["uv", "--version"]),
        ("tmux", ["tmux", "-V"]),
        ("nvim", ["nvim", "--version"]),
        ("helm", ["helm", "version", "--short"]),
    )
    for name, args in probes:
        try:
            command(args)
        except (OSError, subprocess.SubprocessError, RuntimeError) as error:
            raise RuntimeError(name) from error
    try:
        providers = command(["bridgectl", "provider", "list"]).decode(errors="replace").lower()
        if "codex" not in providers or "claude" not in providers:
            raise RuntimeError("required providers are absent")
    except (OSError, subprocess.SubprocessError, RuntimeError) as error:
        raise RuntimeError("bridge-providers") from error
    try:
        pilot_tools()
    except (OSError, subprocess.SubprocessError, RuntimeError) as error:
        raise RuntimeError("pilot-tools") from error
    for provider in ("codex", "claude"):
        try:
            provider_session(provider, workspace)
        except (OSError, subprocess.SubprocessError, RuntimeError) as error:
            raise RuntimeError(provider + "-session") from error


if __name__ == "__main__":
    try:
        if len(sys.argv) != 2:
            raise RuntimeError("workspace-argument")
        main(Path(sys.argv[1]))
    except RuntimeError as error:
        print("FAIL " + str(error))
        raise SystemExit(1) from None
    print("PASS daily-components")
