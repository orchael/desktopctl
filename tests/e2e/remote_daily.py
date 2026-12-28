#!/usr/bin/env python3
"""Opt-in desktop smoke probes. Output contains only a step name, never agent text."""

import json
import os
from pathlib import Path
import re
import selectors
import subprocess
import sys
import time
import uuid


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
            first + " and " + second + "\n", first + second)


def provider_session(provider, workspace):
    prompt, marker = provider_challenge()
    process = subprocess.Popen(
        ["bridgectl", "session", "start", str(workspace), "--provider", provider, "--no-tty"],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        start_new_session=True,
    )
    try:
        process.stdin.write(prompt.encode())
        process.stdin.flush()
        await_provider_answer(process, marker)
    finally:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


def await_provider_answer(process, marker, timeout=180):
    selector = selectors.DefaultSelector()
    selector.register(process.stdout, selectors.EVENT_READ)
    buffer = b""
    deadline = time.monotonic() + timeout
    try:
        while time.monotonic() < deadline:
            for key, _ in selector.select(timeout=1):
                chunk = os.read(key.fileobj.fileno(), 65536)
                if not chunk:
                    # EOF completes a final line that had no newline.
                    if provider_answered(buffer + b"\n", marker):
                        return
                    raise RuntimeError("provider session closed before answering")
                buffer = (buffer + chunk)[-1024 * 1024:]
                # The prompt itself may be echoed by the client. Require the
                # marker on a later line after the initial input was sent.
                if provider_answered(buffer, marker):
                    return
        raise RuntimeError("provider response timed out")
    finally:
        selector.close()


def provider_answered(buffer, marker):
    clean = re.sub(r"\x1b\[[0-9;]*[A-Za-z]", "", buffer.decode(errors="replace"))
    # Ignore the trailing fragment until a newline or EOF completes it.
    for line in clean.split("\n")[:-1]:
        if line.strip() == marker:
            return True
        try:
            event = json.loads(line)
        except ValueError:
            continue
        item = event.get("item", {}) if isinstance(event, dict) else {}
        if isinstance(item, dict) and item.get("type") == "agent_message" and item.get("text", "").strip() == marker:
            return True
    return False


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
        ("codex-version", ["/opt/bridgectl/node_modules/.bin/codex", "--version"]),
        ("claude-version", ["/opt/bridgectl/node_modules/.bin/claude", "--version"]),
        ("opencode-version", ["/opt/bridgectl/node_modules/.bin/opencode", "--version"]),
        ("gemini-version", ["/opt/bridgectl/node_modules/.bin/gemini", "--version"]),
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
