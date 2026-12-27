import hashlib
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "verify_execution_toolchain", Path(__file__).with_name("verify-execution-toolchain.py")
)
toolchain = importlib.util.module_from_spec(spec)
spec.loader.exec_module(toolchain)


class ToolchainTest(unittest.TestCase):
    def test_binaries_require_exact_clean_provenance(self):
        revision = "a" * 40
        module = "github.com/orchael/bridgectl/cmd/bridgectl"
        metadata = (
            f"fixture: go1.26.0\n\tpath\t{module}\n\tbuild\tGOOS=linux\n"
            f"\tbuild\tGOARCH=amd64\n\tbuild\tvcs=git\n"
            f"\tbuild\tvcs.revision={revision}\n\tbuild\tvcs.modified=false\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp) / "bridgectl"
            artifact = b"reviewed fixture"
            binary.write_bytes(artifact)
            digest = hashlib.sha256(artifact).hexdigest()
            toolchain.verify_identity(binary, module, digest, revision, lambda *_: metadata)
            for bad in (
                metadata.replace(revision, "b" * 40),
                metadata.replace("GOARCH=amd64", "GOARCH=arm64"),
                metadata.replace("vcs.modified=false", "vcs.modified=true"),
                metadata.replace(module, "unexpected/executable"),
                metadata.replace(f"\tbuild\tvcs.revision={revision}\n", ""),
            ):
                with self.subTest(bad=bad), self.assertRaises(ValueError):
                    toolchain.verify_identity(binary, module, digest, revision, lambda *_: bad)
            binary.write_bytes(b"tampered after review")
            with self.assertRaisesRegex(ValueError, "digest mismatch"):
                toolchain.verify_identity(binary, module, digest, revision, lambda *_: metadata)

    def test_bridge_must_report_all_components_and_keep_launch_disabled(self):
        capability = dict(protocolVersion=1, bootstrapProfile="execution-v1", launchAvailable=False,
                          providerAdapter=True, ownedWork=True, leaseFence=True, terminationReceipt=True)
        toolchain.verify_capability(Path("/fixture"), "bridgectl", lambda *_: json.dumps(capability))
        for missing in capability:
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                toolchain.verify_capability(Path("/fixture"), "bridgectl",
                                            lambda *_: json.dumps({k: v for k, v in capability.items() if k != missing}))
        for replacement in (dict(launchAvailable=True), dict(leaseFence=False), dict(protocolVersion=True)):
            with self.subTest(replacement=replacement), self.assertRaises(ValueError):
                toolchain.verify_capability(Path("/fixture"), "bridgectl",
                                            lambda *_: json.dumps(capability | replacement))
        with self.assertRaises(FileNotFoundError):
            toolchain.verify_capability(Path("/fixture"), "bridgectl",
                                        lambda *_: Path("/nonexistent/provider-capability").read_text())


if __name__ == "__main__":
    unittest.main()
