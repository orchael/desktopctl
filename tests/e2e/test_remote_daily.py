"""Offline checks for the remote daily smoke protocol."""

import importlib.util
import os
from pathlib import Path
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


SPEC = importlib.util.spec_from_file_location("remote_daily", Path(__file__).with_name("remote_daily.py"))
DAILY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(DAILY)


class DailyRemoteTest(unittest.TestCase):
    def test_provider_challenge_does_not_contain_answer(self):
        prompt, marker = DAILY.provider_challenge()
        self.assertNotIn(marker, prompt)

    def test_codex_session_requires_exact_live_answer_and_stops_bridge(self):
        session_id = "12345678-1234-1234-1234-123456789abc"
        marker = "DAILY_SMOKE_finished"
        for answer, expected_success in ((marker + "\n", True), (marker + " extra\n", False)):
            with self.subTest(answer=answer):
                bridge_calls = [
                    ("Session " + session_id + " started in structured mode.\n").encode(),
                    (session_id + "  codex  running  idle\n").encode(), b"stopped",
                ]
                with mock.patch.object(DAILY, "provider_challenge", return_value=("challenge", marker)), \
                     mock.patch.object(DAILY, "provider_launcher", return_value=("/opt/desktopctl-verified/codex/0.174.0/codex", [])), \
                     mock.patch.object(DAILY, "command", side_effect=bridge_calls) as bridge, \
                     mock.patch.object(DAILY.subprocess, "run", return_value=SimpleNamespace(
                         returncode=0, stdout=answer.encode(), stderr=b"")) as launch:
                    if expected_success:
                        DAILY.provider_session("codex", Path("/workspace/desktopctl"))
                    else:
                        with self.assertRaises(RuntimeError):
                            DAILY.provider_session("codex", Path("/workspace/desktopctl"))
                    self.assertEqual(bridge.call_args_list[-1].args[0],
                                     ["bridgectl", "session", "stop", session_id])
                    self.assertEqual(launch.call_args.args[0][0],
                                     "/opt/desktopctl-verified/codex/0.174.0/codex")

    def test_provider_rejects_failed_or_timed_out_cli(self):
        with mock.patch.object(DAILY, "bridge_provider_session"), \
             mock.patch.object(DAILY, "provider_challenge", return_value=("challenge", "answer")), \
             mock.patch.object(DAILY, "provider_launcher", return_value=("/opt/desktopctl-verified/codex/0.174.0/codex", [])):
            for outcome in (SimpleNamespace(returncode=1, stdout=b"answer\n", stderr=b""),
                            SimpleNamespace(returncode=0, stdout=b"answer\n", stderr=b"Code Mode is unavailable"),
                            subprocess.TimeoutExpired("codex", 90)):
                with self.subTest(outcome=type(outcome).__name__), \
                     mock.patch.object(DAILY.subprocess, "run", side_effect=(outcome
                         if isinstance(outcome, Exception) else None),
                         return_value=(outcome if not isinstance(outcome, Exception) else None)):
                    with self.assertRaises((RuntimeError, subprocess.TimeoutExpired)):
                        DAILY.provider_session("codex", Path("/workspace/desktopctl"))

    def test_claude_bridge_interactive_session_is_stopped(self):
        session_id = "12345678-1234-1234-1234-123456789abc"
        process = mock.Mock()
        with mock.patch.object(DAILY, "bridge_sessions", side_effect=[{}, {session_id: "attached"}]), \
             mock.patch.object(DAILY.subprocess, "Popen", return_value=process), \
             mock.patch.object(DAILY, "command", return_value=b"stopped") as bridge:
            DAILY.bridge_provider_session("claude", Path("/workspace/desktopctl"))
        bridge.assert_called_once_with(["bridgectl", "session", "stop", session_id])
        process.terminate.assert_called_once()

    def test_claude_attach_is_reaped_when_session_stop_fails(self):
        session_id = "12345678-1234-1234-1234-123456789abc"
        for failure in (RuntimeError("stop failed"), subprocess.TimeoutExpired("bridgectl", 45)):
            with self.subTest(failure=type(failure).__name__):
                process = mock.Mock()
                with mock.patch.object(DAILY, "bridge_sessions", side_effect=[{}, {session_id: "attached"}]), \
                     mock.patch.object(DAILY.subprocess, "Popen", return_value=process), \
                     mock.patch.object(DAILY, "command", side_effect=failure):
                    with self.assertRaises(type(failure)):
                        DAILY.bridge_provider_session("claude", Path("/workspace/desktopctl"))
                process.terminate.assert_called_once()
                process.wait.assert_called_once_with(timeout=5)

    def test_claude_credential_override_matches_bridge_order(self):
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory) / "agents.env"
            override = Path(directory) / "desktop-secrets.conf"
            base.write_text("CLAUDE_CODE_OAUTH_TOKEN='base'\n")
            override.write_text("CLAUDE_CODE_OAUTH_TOKEN='override'\n")
            with mock.patch.object(DAILY, "Path", side_effect=[base, override]):
                env = DAILY.claude_environment()
            self.assertEqual(env["CLAUDE_CODE_OAUTH_TOKEN"], "override")

    def test_provider_launcher_uses_configured_binary_and_arguments(self):
        with tempfile.TemporaryDirectory() as directory:
            config = Path(directory) / "config.yaml"
            config.write_text("providers:\n  codex:\n    binary: /opt/desktopctl-verified/codex/0.174.0/codex\n    args: []\n")
            with mock.patch.object(DAILY, "Path", return_value=config):
                self.assertEqual(DAILY.provider_version_command("codex"),
                                 ["/opt/desktopctl-verified/codex/0.174.0/codex", "--version"])

    def test_pilot_reply_uses_matching_request_id(self):
        reader, writer = os.pipe()
        try:
            os.write(writer, b'{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"pilot"}}}\n')
            os.write(writer, b'{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"browser_start"}]}}\n')
            with os.fdopen(reader, "rb") as stdout:
                result = DAILY.mcp_reply(SimpleNamespace(stdout=stdout), 2, timeout=1)
            self.assertEqual(result["tools"][0]["name"], "browser_start")
        finally:
            os.close(writer)


if __name__ == "__main__":
    unittest.main()
