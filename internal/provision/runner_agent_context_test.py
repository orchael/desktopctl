import importlib.util
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("runner_agent_context.py")
spec = importlib.util.spec_from_file_location("runner_agent_context", SCRIPT)
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class RunnerAgentContextTest(unittest.TestCase):
    def test_preserves_other_rules_and_is_idempotent(self):
        with tempfile.TemporaryDirectory() as root:
            home = Path(root)
            for directory, name in ((".codex", "AGENTS.md"), (".claude", "CLAUDE.md")):
                path = home / directory / name
                path.parent.mkdir()
                path.write_text("Ballast guidance\n", encoding="utf-8")
            profile = home / "agent-context.md"
            profile.write_text("MCA MCP is installed.\n", encoding="utf-8")
            command = [sys.executable, str(SCRIPT), "--home", root,
                       "--workspace", "/workspace", "--profile-context", str(profile)]
            subprocess.run(command, check=True)
            subprocess.run(command, check=True)
            for path in (home / ".codex/AGENTS.md",
                         home / ".config/bridgectl/codex-home/AGENTS.md",
                         home / ".claude/CLAUDE.md"):
                content = path.read_text(encoding="utf-8")
                self.assertEqual(content.count(module.START), 1)
                self.assertIn("MCA MCP is installed.", content)
                self.assertIn("/workspace/<repository>", content)
            self.assertTrue((home / ".codex/AGENTS.md").read_text().startswith("Ballast guidance\n"))
            self.assertTrue((home / ".claude/CLAUDE.md").read_text().startswith("Ballast guidance\n"))

    def test_refuses_symlink_and_bad_markers(self):
        with tempfile.TemporaryDirectory() as root:
            home = Path(root)
            codex = home / ".codex"
            codex.mkdir()
            outside = home / "outside.md"
            outside.write_text("leave alone", encoding="utf-8")
            (codex / "AGENTS.md").symlink_to(outside)
            with self.assertRaises(ValueError):
                module.replace_block(codex / "AGENTS.md", "new")
            self.assertEqual(outside.read_text(), "leave alone")
            (codex / "AGENTS.md").unlink()
            (codex / "AGENTS.md").write_text(module.START, encoding="utf-8")
            with self.assertRaises(ValueError):
                module.replace_block(codex / "AGENTS.md", "new")


if __name__ == "__main__":
    unittest.main()
