"""Offline checks for the remote daily smoke protocol."""

import importlib.util
import os
from pathlib import Path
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
                    session_id.encode(), b"stopped",
                ]
                with mock.patch.object(DAILY, "provider_challenge", return_value=("challenge", marker)), \
                     mock.patch.object(DAILY, "command", side_effect=bridge_calls) as bridge, \
                     mock.patch.object(DAILY.subprocess, "run", return_value=SimpleNamespace(
                         returncode=0, stdout=answer.encode())):
                    if expected_success:
                        DAILY.provider_session("codex", Path("/workspace/desktopctl"))
                    else:
                        with self.assertRaises(RuntimeError):
                            DAILY.provider_session("codex", Path("/workspace/desktopctl"))
                    self.assertEqual(bridge.call_args_list[-1].args[0],
                                     ["bridgectl", "session", "stop", session_id])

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
