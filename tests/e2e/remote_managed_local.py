#!/usr/bin/env python3
"""Verify first-boot managed defaults on a fresh local-workspace desktop."""

import hashlib
import json
from pathlib import Path
import stat
import subprocess
import sys

import yaml


CODEX_SHA = "3ad531ae35b6619a9a6545d8d337aefb6efe9a63c7595da813a2c1e837944c1f"
CODEX = Path("/opt/desktopctl-verified/codex/0.174.0") / CODEX_SHA / "codex"
HOST = CODEX.with_name("codex-code-mode-host")
HOST_SHA = "97fccc459ee93f9592217edeb50b203165f7a30792d817afbe5759ce159c02b1"
CONFIG = Path("/home/ubuntu/.config/bridgectl/config.yaml")


def main(repo):
    workspace = Path("/workspace")
    if (subprocess.check_output(["findmnt", "-n", "-o", "TARGET", "-T", str(workspace)], text=True).strip() != "/"
            or not (repo / ".git").is_dir() or repo.parent != workspace):
        raise RuntimeError("local workspace or clone is missing")
    claude = json.loads(Path("/home/ubuntu/.claude.json").read_text(encoding="utf-8"))
    if claude.get("projects", {}).get("/workspace", {}).get("hasTrustDialogAccepted") is not True:
        raise RuntimeError("Claude workspace trust is absent")

    config = yaml.safe_load(CONFIG.read_text(encoding="utf-8"))
    provider = config["providers"]["codex"]
    if (provider.get("binary") != str(CODEX) or provider.get("args") != []
            or provider.get("agent") != "codex" or provider.get("permission_preset") != "edit"):
        raise RuntimeError("managed Codex provider is not configured")
    for path, digest in ((CODEX, CODEX_SHA), (HOST, HOST_SHA)):
        info = path.lstat()
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != 0
                or stat.S_IMODE(info.st_mode) != 0o555
                or hashlib.sha256(path.read_bytes()).hexdigest() != digest):
            raise RuntimeError("native Codex pin is invalid")
    if subprocess.check_output([str(CODEX), "--version"], text=True).strip() != "codex-cli 0.174.0":
        raise RuntimeError("native Codex version is invalid")

    pid = subprocess.check_output(["systemctl", "--user", "show", "bridgectl.service", "-p", "MainPID", "--value"], text=True).strip()
    if not pid or pid == "0":
        raise RuntimeError("Bridge service is stopped")
    values = dict(item.split(b"=", 1) for item in Path(f"/proc/{pid}/environ").read_bytes().split(b"\0") if b"=" in item)
    if (values.get(b"BRIDGECTL_VERIFIED_CODEX_APPROVALS") != b"1"
            or values.get(b"BRIDGECTL_CLAUDE_EXACT_APPROVALS") != b"1"
            or b"BRIDGE_CODEX_UNPROTECTED" in values
            or b"BRIDGE_CLAUDE_UNPROTECTED" in values):
        raise RuntimeError("remote approval gates are not active")


if __name__ == "__main__":
    try:
        if len(sys.argv) != 2:
            raise RuntimeError("repo argument is required")
        main(Path(sys.argv[1]))
    except Exception:
        print("FAIL managed-local")
        raise SystemExit(1) from None
    print("PASS managed-local")
