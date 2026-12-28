"""Offline checks for the remote daily smoke protocol and answer predicate."""

import importlib.util
import os
from pathlib import Path
import subprocess
import sys
from types import SimpleNamespace
import unittest


SPEC = importlib.util.spec_from_file_location("remote_daily", Path(__file__).with_name("remote_daily.py"))
DAILY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(DAILY)


class DailyRemoteTest(unittest.TestCase):
    def test_provider_challenge_cannot_be_answered_by_wrapped_echo(self):
        prompt, marker = DAILY.provider_challenge()
        self.assertNotIn(marker, prompt)
        wrapped_echo = ("provider> " + prompt.replace(" and ", "\nand ")).encode()
        self.assertFalse(DAILY.provider_answered(wrapped_echo, marker))

    def test_provider_answer_written_before_exit_is_accepted(self):
        marker = "DAILY_SMOKE_finished"
        process = subprocess.Popen(
            [sys.executable, "-c", "print('" + marker + "')"],
            stdout=subprocess.PIPE,
        )
        try:
            process.wait(timeout=2)
            DAILY.await_provider_answer(process, marker, timeout=1)
        finally:
            process.stdout.close()

    def test_provider_answer_requires_actual_answer(self):
        marker = "DAILY_SMOKE_123"
        prompt = ("Reply with exactly this token and no other text: " + marker + "\n").encode()
        self.assertFalse(DAILY.provider_answered(prompt, marker))
        self.assertFalse(DAILY.provider_answered(marker.encode(), marker))
        self.assertFalse(DAILY.provider_answered((marker + " extra\n").encode(), marker))
        self.assertTrue(DAILY.provider_answered(prompt + (marker + "\n").encode(), marker))
        event = b'{"type":"item.completed","item":{"type":"agent_message","text":"DAILY_SMOKE_123"}}\n'
        self.assertTrue(DAILY.provider_answered(event, marker))
        self.assertFalse(DAILY.provider_answered(event, "DAILY_SMOKE_456"))

    def test_split_token_with_trailing_text_is_rejected(self):
        marker = "DAILY_SMOKE_partial"
        script = (
            "import sys,time; sys.stdout.write('" + marker + "'); sys.stdout.flush(); "
            "time.sleep(0.05); sys.stdout.write(' extra\\n'); sys.stdout.flush()"
        )
        process = subprocess.Popen([sys.executable, "-c", script], stdout=subprocess.PIPE)
        try:
            with self.assertRaises(RuntimeError):
                DAILY.await_provider_answer(process, marker, timeout=1)
            process.wait(timeout=2)
        finally:
            process.stdout.close()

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
