"""Offline tests. No live downloads, credentials or user service."""

import hashlib
import contextlib
import io
from pathlib import Path
import stat
import tempfile
import unittest
from unittest.mock import patch

import yaml

import verified_approvals as policy


class ProvisioningTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name) / "config.yaml"
        self.config = {
            "providers": {
                "codex": {"binary": "/usr/bin/node", "args": [policy.NODE_SCRIPT],
                          "required_env": ["OPENAI_API_KEY"]},
                "claude": {"binary": policy.CLAUDE, "args": []},
            },
            "allowed_paths": ["/workspace"],
            "persistence": {"db_path": "/home/ubuntu/.config/bridgectl/sessions.db"},
        }
        self.write_config()

    def write_config(self):
        self.path.write_text(yaml.safe_dump(self.config), encoding="utf-8")
        self.path.chmod(0o600)
        return self.path.read_bytes()

    @patch.object(policy, "check_workspace")
    @patch.object(policy, "check_codex")
    def test_workspace_edits_keep_stock_binary_unless_verified(self, pin, workspace):
        for verified in [False, True]:
            with self.subTest(verified=verified):
                self.write_config()
                policy.configure(self.path, verified, False, edits=True)
                expected = dict(self.config["providers"]["codex"], agent="codex", permission_preset="edit")
                if verified:
                    expected.update(binary=str(policy.CODEX), args=[])
                settings = yaml.safe_load(self.path.read_text())
                self.assertEqual(settings["providers"]["codex"], expected)
                self.assertEqual(settings["providers"]["claude"], self.config["providers"]["claude"])
                self.assertEqual(pin.called, verified)
                workspace.assert_called_with(Path("/workspace"), self.path.parent / "codex-home")

    @patch.object(policy, "check_workspace")
    def test_workspace_edits_reject_custom_policy_and_additional_roots(self, check):
        stock = self.config["providers"]["codex"]
        for changes in [{"permission_preset": "review", "agent": "codex"},
                        {"fallbacks": ["other"]}, {"args": [policy.NODE_SCRIPT, "--sandbox", "read-only"]},
                        {"transport": "stdio"}, {"agent": "claude"}]:
            self.config["providers"]["codex"] = {**stock, **changes}
            before = self.write_config()
            with self.assertRaises(ValueError):
                policy.configure(self.path, False, False, edits=True)
            self.assertEqual(before, self.path.read_bytes())
        self.config["providers"]["codex"] = stock
        self.config["allowed_paths"].append("/other")
        with self.assertRaises(ValueError):
            self.write_config()
            policy.configure(self.path, False, False, edits=True)
        check.assert_not_called()

    @patch.object(policy.grp, "getgrnam")
    @patch.object(policy.subprocess, "check_output")
    def test_workspace_must_be_empty_and_limited_to_desktop_writers(self, acl, group):
        group.return_value.gr_gid = 123
        acl.return_value = "user::rwx\ngroup::rwx\ngroup:123:rwx\ndefault:group:123:rwx\nother::r-x\n"
        root = self.path.parent / "workspace"
        root.mkdir(mode=0o700)
        home = self.path.parent / "codex-home"
        home.mkdir()
        policy.check_workspace(root, home)
        settings = home / "config.toml"
        settings.write_text('sandbox_mode = "workspace-write"\napproval_policy = "on-request"')
        self.assertTrue(policy.check_workspace(root, home))
        for setting in ['sandbox_mode = "read-only"', 'approval_policy = "untrusted"',
                        '[sandbox_workspace_write]\nnetwork_access = true']:
            settings.write_text(setting)
            self.assertFalse(policy.check_workspace(root, home))
        settings.unlink()
        stale = root / ".git"
        stale.mkdir()
        with self.assertRaises(ValueError):
            policy.check_workspace(root, home)
        stale.rmdir()
        acl.return_value += "default:group:456:rwx\n"
        with self.assertRaises(ValueError):
            policy.check_workspace(root, home)

    @patch.object(policy, "check_workspace", return_value=False)
    @patch.object(policy, "check_codex")
    def test_explicit_codex_policy_skips_default_edits_but_keeps_verified_launcher(self, check, workspace):
        policy.configure(self.path, True, False, edits=True)
        settings = yaml.safe_load(self.path.read_text())
        self.assertEqual(settings["providers"]["codex"]["binary"], str(policy.CODEX))
        self.assertEqual(settings["providers"]["codex"]["args"], [])
        self.assertNotIn("permission_preset", settings["providers"]["codex"])
        check.assert_called_once_with()
        workspace.assert_called_once()

    @patch.object(policy, "check_codex")
    def test_codex_only_preserves_other_settings_and_is_idempotent(self, check):
        policy.configure(self.path, True, False)
        self.config["providers"]["codex"].update(binary=str(policy.CODEX), args=[])
        self.assertEqual(yaml.safe_load(self.path.read_text()), self.config)
        self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)
        before = self.path.stat().st_ino
        policy.configure(self.path, True, False)
        self.assertEqual(before, self.path.stat().st_ino)
        self.assertEqual(check.call_count, 2)

    @patch.object(policy, "check_claude")
    def test_claude_only_does_not_replace_codex(self, check):
        before = self.path.read_bytes()
        policy.configure(self.path, False, True)
        check.assert_called_once_with()
        self.assertEqual(self.path.read_bytes(), before)

    @patch.object(policy, "check_codex")
    def test_custom_launcher_or_policy_left_untouched(self, _check):
        stock = self.config["providers"]["codex"]
        for key, value in [
            ("args", [policy.NODE_SCRIPT, "--sandbox", "read-only"]),
            ("transport", "stdio"), ("permission_preset", "review"),
            ("binary", "/usr/local/bin/custom"), ("fallbacks", ["alias"]),
        ]:
            with self.subTest(key=key):
                self.config["providers"]["codex"] = {**stock, key: value}
                before = self.write_config()
                with self.assertRaises(ValueError):
                    policy.configure(self.path, True, False)
                self.assertEqual(self.path.read_bytes(), before)

    def test_missing_store_and_untrusted_config_fail_closed(self):
        self.config["persistence"]["db_path"] = ""
        before = self.write_config()
        with self.assertRaises(ValueError):
            policy.configure(self.path, True, True)
        self.path.chmod(0o644)
        with self.assertRaises(ValueError):
            policy.configure(self.path, True, True)
        self.assertEqual(self.path.read_bytes(), before)

    def test_download_hash_is_for_uncompressed_executable(self):
        self.assertIn("/rust-v0.174.0/codex-x86_64-unknown-linux-musl.tar.gz", policy.URL)
        self.assertIn("/rust-v0.174.0/codex-code-mode-host-x86_64-unknown-linux-musl.tar.gz", policy.HOST_URL)
        self.assertEqual(policy.HOST, policy.CODEX.with_name("codex-code-mode-host"))
        with self.assertRaises(ValueError):
            policy.verify_digest(self.path)
        with patch.object(policy, "CODEX_SHA", hashlib.sha256(self.path.read_bytes()).hexdigest()):
            policy.verify_digest(self.path)
        with self.assertRaises(ValueError):
            policy.verify_digest(self.path, policy.HOST_SHA)

    @patch.object(policy, "check_artifact")
    def test_codex_integrity_requires_companion_host(self, check):
        policy.check_codex()
        self.assertEqual(check.call_args_list[0].args, (policy.CODEX, policy.CODEX_SHA))
        self.assertEqual(check.call_args_list[1].args, (policy.HOST, policy.HOST_SHA))

    @patch.object(policy, "check_codex")
    def test_health_check_verifies_configured_native_runtime(self, check):
        with patch.object(policy, "CONFIG", self.path):
            self.assertFalse(policy.check_configured_codex())
            check.assert_not_called()
            self.config["providers"]["codex"].update(binary=str(policy.CODEX), args=[])
            self.write_config()
            self.assertTrue(policy.check_configured_codex())
            check.assert_called_once_with()
            self.config["providers"]["codex"]["binary"] = str(policy.HOST)
            self.write_config()
            with self.assertRaises(ValueError):
                policy.check_configured_codex()
        with patch.object(policy, "CONFIG", self.path.parent / "missing"):
            with self.assertRaises(ValueError):
                policy.check_configured_codex(self.path)

    @patch.object(policy, "check_configured_codex")
    def test_health_check_is_read_only_for_desktop_user(self, check):
        with patch.object(policy.sys, "argv", ["verified_approvals", "--check-codex", str(self.path)]), \
             patch.object(policy.os, "geteuid", return_value=1000), \
             contextlib.redirect_stdout(io.StringIO()):
            policy.main()
        check.assert_called_once_with(self.path)
        with patch.object(policy.sys, "argv", ["verified_approvals", "--install-codex"]), \
             patch.object(policy.os, "geteuid", return_value=1000), \
             contextlib.redirect_stderr(io.StringIO()), \
             self.assertRaises(SystemExit):
            policy.main()

    @patch.object(policy.subprocess, "run")
    def test_claude_version_floor(self, run):
        run.return_value.stdout = "2.1.294 (Claude Code)\n"
        with self.assertRaises(ValueError):
            policy.check_claude()
        run.return_value.stdout = "2.1.332 (Claude Code)\n"
        policy.check_claude()

    @patch.object(policy.platform, "machine", return_value="aarch64")
    def test_rejects_unsupported_architecture(self, _machine):
        with self.assertRaises(ValueError):
            policy.install_codex()
