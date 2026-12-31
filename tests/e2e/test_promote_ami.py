"""Contract checks for the exact-image AMI promotion gate."""

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
AMI = "ami-0123456789abcdef0"
ACCOUNT = "819363892004"
VERSION = "0.11.1"
REVISION = "a" * 40


class PromoteAMITest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = Path(self.temp.name)
        self.marker = self.dir / "published"
        aws = self.dir / "aws"
        aws.write_text(
            "#!/usr/bin/env python3\n"
            "import json, os, pathlib, sys\n"
            "args = sys.argv[1:]\n"
            "if args[:2] == ['sts', 'get-caller-identity']:\n"
            "    print(os.environ['FAKE_ACCOUNT'])\n"
            "elif args[:2] == ['ec2', 'modify-image-attribute']:\n"
            "    pathlib.Path(os.environ['FAKE_MARKER']).write_text('published')\n"
            "elif args[:2] == ['ec2', 'get-image-block-public-access-state']:\n"
            "    print(os.environ.get('FAKE_SHARING_STATE', 'unblocked'))\n"
            "elif args[:2] == ['ec2', 'describe-images']:\n"
            "    if '--query' in args:\n"
            "        print('True' if pathlib.Path(os.environ['FAKE_MARKER']).exists() else 'False')\n"
            "    else:\n"
            "        print(os.environ['FAKE_IMAGE'])\n"
            "else:\n"
            "    sys.exit(2)\n",
            encoding="utf-8",
        )
        aws.chmod(0o755)
        git = self.dir / "git"
        git.write_text(
            "#!/usr/bin/env python3\n"
            "import os, sys\n"
            "args = sys.argv[1:]\n"
            "if args[:1] == ['-C']: args = args[2:]\n"
            "if args[:1] == ['rev-parse']: print(os.environ['FAKE_REVISION'])\n"
            "elif args[:1] == ['status']: print('')\n"
            "else: sys.exit(2)\n",
            encoding="utf-8",
        )
        git.chmod(0o755)
        self.image = {
            "Images": [
                {
                    "ImageId": AMI,
                    "OwnerId": ACCOUNT,
                    "State": "available",
                    "Public": False,
                    "Name": "desktopctl-v0-20261228-1798440874",
                    "Tags": [
                        {"Key": key, "Value": value}
                        for key, value in {
                            "ManagedBy": "desktopctl-packer",
                            "DesktopctlVersion": VERSION,
                            "DesktopWebVersion": VERSION,
                            "BridgeVersion": "v1.13.2",
                            "ec2:SharedTag/BridgeVersion": "v1.13.2",
                            "ManagedProviderHelperSHA256": "a" * 64,
                            "ec2:SharedTag/ManagedProviderHelperSHA256": "a" * 64,
                            "ec2:SharedTag/HibernationVerified": "false",
                        }.items()
                    ],
                }
            ]
        }
        self.components = self.state("daily-components", "a" * 16)
        self.lifecycle = self.state("daily-lifecycle", "b" * 16)

    def state(self, scenario, run_id):
        path = self.dir / f"{scenario}.json"
        path.write_text(
            json.dumps(
                {
                    "scenario": scenario,
                    "test_version": VERSION,
                    "test_revision": REVISION,
                    "cli_version": VERSION,
                    "cli_revision": REVISION,
                    "release_eligible": True,
                    "ami_id": AMI,
                    "profile": "marka",
                    "region": "us-east-2",
                    "result": "passed",
                    "run_id": run_id,
                    "desktop_created": True,
                    "desktop_terminated": True,
                    "workspace_created": True,
                    "workspace_deleted": True,
                }
            ),
            encoding="utf-8",
        )
        return path

    def run_gate(self, *extra):
        env = os.environ.copy()
        env.update(
            PATH=f"{self.dir}:{env['PATH']}",
            FAKE_ACCOUNT=ACCOUNT,
            FAKE_MARKER=str(self.marker),
            FAKE_IMAGE=json.dumps(self.image),
            FAKE_SHARING_STATE=getattr(self, "sharing_state", "unblocked"),
            FAKE_REVISION=REVISION,
        )
        return subprocess.run(
            [
                "bash",
                str(ROOT / "scripts/promote-ami.sh"),
                "--profile",
                "marka",
                "--account-id",
                ACCOUNT,
                "--region",
                "us-east-2",
                "--ami",
                AMI,
                "--version",
                VERSION,
                "--components-state",
                str(self.components),
                "--lifecycle-state",
                str(self.lifecycle),
                *extra,
            ],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )

    def test_requires_apply_after_validating_both_runs(self):
        result = self.run_gate()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.marker.exists())
        result = self.run_gate("--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.marker.exists())

    def test_rejects_failed_smoke_and_mismatched_image(self):
        state = json.loads(self.components.read_text(encoding="utf-8"))
        state["result"] = "failed"
        self.components.write_text(json.dumps(state), encoding="utf-8")
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())
        state["result"] = "passed"
        self.components.write_text(json.dumps(state), encoding="utf-8")
        self.image["Images"][0]["ImageId"] = "ami-11111111111111111"
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())

    def test_rejects_ineligible_smoke_evidence(self):
        state = json.loads(self.components.read_text(encoding="utf-8"))
        state["release_eligible"] = False
        self.components.write_text(json.dumps(state), encoding="utf-8")
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())
        state["release_eligible"] = True
        state["cli_version"] = "0.11.0"
        self.components.write_text(json.dumps(state), encoding="utf-8")
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())

    def test_rejects_blocked_public_sharing(self):
        self.sharing_state = "block-new-sharing"
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())

    def test_rejects_missing_or_mismatched_shared_helper_digest(self):
        tags = self.image["Images"][0]["Tags"]
        for tag in tags:
            if tag["Key"] == "ec2:SharedTag/ManagedProviderHelperSHA256":
                tag["Value"] = "b" * 64
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())
        tags[:] = [tag for tag in tags if tag["Key"] != "ec2:SharedTag/ManagedProviderHelperSHA256"]
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())

    def test_rejects_same_version_with_other_revision(self):
        state = json.loads(self.components.read_text(encoding="utf-8"))
        state["cli_revision"] = "b" * 40
        self.components.write_text(json.dumps(state), encoding="utf-8")
        self.assertNotEqual(self.run_gate("--apply").returncode, 0)
        self.assertFalse(self.marker.exists())


if __name__ == "__main__":
    unittest.main()
