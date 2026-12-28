#!/usr/bin/env python3
"""Verify the pinned, disabled execution toolchain on the image builder."""

import hashlib
import json
import os
import re
import subprocess
from pathlib import Path


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def verify_identity(path, module, digest, revision, run):
    require(re.fullmatch(r"[0-9a-f]{64}", digest), "missing reviewed binary digest")
    require(re.fullmatch(r"[0-9a-f]{40}", revision), "missing reviewed source revision")
    actual_digest = hashlib.sha256()
    with path.open("rb") as artifact:
        for chunk in iter(lambda: artifact.read(1024 * 1024), b""):
            actual_digest.update(chunk)
    require(actual_digest.hexdigest() == digest, "binary digest mismatch")
    metadata = run("/usr/local/go/bin/go", "version", "-m", str(path))
    rows = [line.strip().split("\t", 1) for line in metadata.splitlines()[1:]]
    fields = [value for name, value in rows if name == "path"] if all(len(row) == 2 for row in rows) else []
    require(fields == [module], "unexpected Go executable identity")
    settings = dict(value.split("=", 1) for name, value in rows if name == "build" and "=" in value)
    require(all(settings.get(name) == value for name, value in {
        "GOOS": "linux", "GOARCH": "amd64", "vcs": "git", "vcs.revision": revision,
        "vcs.modified": "false",
    }.items()), "binary is not from the exact clean reviewed Linux amd64 source")


def verify_capability(path, implementation, run):
    cap = json.loads(run(str(path), "execution-image-capabilities"))
    require(isinstance(cap, dict) and type(cap.get("protocolVersion")) is int
            and cap["protocolVersion"] == 1 and cap.get("bootstrapProfile") == "execution-v1"
            and cap.get("launchAvailable") is False, "unexpected execution image capability")
    if implementation == "bridgectl":
        require(all(cap.get(field) is True for field in (
            "providerAdapter", "ownedWork", "leaseFence", "terminationReceipt"
        )), "bridgectl is missing a required execution host capability")


def command(*args):
    result = subprocess.run(args, check=True, capture_output=True, text=True, timeout=15,
                            env={"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/nonexistent"})
    return result.stdout


def main():
    try:
        for implementation, binary in (("desktopctl", "/usr/local/bin/desktopctl"),
                                       ("bridgectl", "/usr/bin/bridgectl")):
            path = Path(binary)
            name = "EXECUTION_" + implementation.upper()
            verify_identity(path, f"github.com/orchael/{implementation}/cmd/{implementation}",
                            os.environ[name + "_SHA256"], os.environ[name + "_REVISION"], command)
            verify_capability(path, implementation, command)
    except (KeyError, ValueError, OSError, subprocess.SubprocessError) as error:
        raise SystemExit(f"execution toolchain verification failed: {error}") from None


if __name__ == "__main__":
    main()
