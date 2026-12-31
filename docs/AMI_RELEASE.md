# CLI, desktop web, and AMI release

This is the repository-specific release procedure used with Ballast's release
stage. `Publish` tags and publishes the CLI and desktop web package. An AMI is
then baked privately, tested, and promoted by its exact ID. Keep the test
evidence and AMI ID in the release record or PR; a tag, a passing unit test,
and a public image each prove different things.

## 1. Merge and publish the packages

Merge reviewed code only after the PR checks pass. Run the GitHub Actions
`Publish` workflow from `main` with `patch`, `minor`, or `major` as appropriate.
It updates `internal/version/version.go` and both web package versions, commits
and creates `v<version>`, then publishes the CLI and `@orchael/desktopctl`.
Wait for both publish jobs to pass. The Packer bake downloads that exact web
package, so a package release must precede the standard AMI build.

Pull the release commit and build the CLI from it. Check that its `version`
output matches the tag. Work from a clean release tag checkout while smoke
testing: the E2E runner verifies the tag commit, the CLI's Go VCS revision,
and its clean build metadata before recording promotion eligibility. Run `go test ./...` and the
relevant web checks before the GitHub release; the publish jobs run them again
from the tag.
The provider helper's offline tests use Python 3 and the pinned dependencies
in `tests/e2e/requirements.txt` (including `tomli` before Python 3.11):

```bash
python3 -m pip install --requirement tests/e2e/requirements.txt
python3 -m unittest discover -s internal/provision -p 'verified_approvals_test.py'
```

## 2. Build a private candidate

Verify the AWS profile, account, region, and config before any provisioning.
For the dev foundation used in this repository:

```bash
aws sts get-caller-identity --profile marka --query Account --output text
make build
bin/desktopctl version
candidate_config=$(mktemp /tmp/desktopctl-ami-release-XXXXXX.yaml)
cp ~/.config/desktopctl/config-dev-us-east-2.yaml "$candidate_config"
chmod 600 "$candidate_config"
bin/desktopctl --config "$candidate_config" --profile marka ami build --regions us-east-2
```

Record the emitted AMI ID. A private build writes AMI history and updates the
active pin **in the selected config**; using a disposable config avoids changing
the operator's usual pin before validation. The AMI should be `available`,
`Public=false`, owned by the expected account, and tagged with the release's
`DesktopctlVersion`, `DesktopWebVersion`, `BridgeVersion`, and
`ManagedProviderHelperSHA256`. The last tag is the SHA-256 of the root-owned
helper baked at `/usr/local/bin/desktopctl-verified-approvals`. A default
managed provider setup checks the file against the AMI tag at boot and fails
closed if it is absent or changed. Older AMIs without the tag do not enable
the new Codex edits or remote review defaults.

If Ansible Galaxy returns HTTP 503, stage a copy of the same Packer inputs and
install the collections from the pinned Git commits used by
`.github/workflows/lint.yml`. Packer's Ansible provisioner otherwise forces a
Galaxy install even when the collections are already present. Only remove that
forced install from the staged copy; keep the collection versions and all
other build inputs fixed:

```bash
stage=$(mktemp -d /tmp/desktopctl-ami-stage-XXXXXX)
mkdir -p "$stage/internal"
cp -a packer ansible "$stage/"
cp -a internal/provision "$stage/internal/"
sed -i '/^[[:space:]]*galaxy_file[[:space:]]*=/d; /^[[:space:]]*galaxy_force_install[[:space:]]*=/d' \
  "$stage/packer/ubuntu-desktop.pkr.hcl"
ansible-galaxy collection install --force --no-deps -p /tmp/desktopctl-collections \
  git+https://github.com/ansible-collections/ansible.posix.git,31376a3ee6bda4ff735ce43bf76e808a6593873f \
  git+https://github.com/ansible-collections/community.general.git,127e59a2da44c36ee875f4c9b4381834dfc9f867
bin/desktopctl --config "$candidate_config" --profile marka ami build \
  --packer-dir "$stage/packer" --regions us-east-2
```

Packer's `ANSIBLE_COLLECTIONS_PATH` is `/tmp/desktopctl-collections`, so that
path is required for the staged build. Record that the fallback was used. Build
failures may leave no AMI; verify Packer's cleanup before retrying.

## 3. Smoke test the exact AMI

From the clean release checkout, run both daily scenarios. Each creates and
removes its own desktop and EFS workspace. Save the two printed `state.json`
paths and confirm both `selected AMI` lines show the candidate ID.

```bash
bash scripts/e2e.sh --config ~/.config/desktopctl/config-dev-us-east-2.yaml --profile marka \
  --cli ./bin/desktopctl --ami AMI_ID --scenario daily-components --timeout 45m
bash scripts/e2e.sh --config ~/.config/desktopctl/config-dev-us-east-2.yaml --profile marka \
  --cli ./bin/desktopctl --ami AMI_ID --scenario daily-lifecycle --timeout 60m
```

The state files record the scenario, clean checkout version, verified CLI
version, AMI ID, result, release eligibility, and fixture cleanup. Promotion
requires fresh runs: reusing a fixture clears its release eligibility because
it may have been repaired after a failure. A failed run retains its resources for diagnosis. After
inspection, clean up only that run with
`bash scripts/e2e.sh --cli ./bin/desktopctl --cleanup /path/to/state.json`.
Do not promote while either scenario fails or cleanup is incomplete.

Also launch a fresh **local** workspace from the same candidate. The two
automated daily scenarios use EFS and cannot exercise the new local trust and
edit defaults. This check reads the resulting Claude trust entry, configured
native Codex launcher, checksum, permissions, and live daemon gates; then the
daily probe challenges both configured provider launchers. Use the dev profile
and the SSH key from the selected desktopctl config. Disable any configured
desktop setup profile for this baseline defaults test:

```bash
(
set -euo pipefail
local_name="ami-local-$(date -u +%Y%m%d%H%M%S)"
local_result=$(mktemp /tmp/desktopctl-ami-local-XXXXXX.json)
ssh_key=$(python3 - "$candidate_config" <<'PY'
from pathlib import Path
import sys
import yaml
config = yaml.safe_load(Path(sys.argv[1]).read_text(encoding="utf-8"))
key = (config.get("desktop") or {}).get("ssh_key_path")
if not key:
    key = next((str(path) for name in ("id_ed25519", "id_rsa")
                if (path := Path.home() / ".ssh" / name).is_file()), "")
if not key or not Path(key).expanduser().is_file():
    raise SystemExit("configured SSH key is unavailable")
print(Path(key).expanduser())
PY
)
printf 'Local smoke desktop name: %s\n' "$local_name"
bin/desktopctl --config "$candidate_config" --profile marka create \
  --env dev --name "$local_name" --github-owner orchael --workspace-mode local \
  --desktop-profile '' \
  --repo github.com/orchael/desktopctl --instance-type m7i.large \
  --ami AMI_ID --json > "$local_result"
local_id=$(jq -r .desktop_id "$local_result")
ssh_target=$(jq -er .ssh_target "$local_result")
instance_id=$(bin/desktopctl --config "$candidate_config" --profile marka \
  status "$local_id" --json | jq -r .instance_id)
if ssh -i "$ssh_key" -o HostKeyAlias="$instance_id" \
     -o StrictHostKeyChecking=accept-new -o BatchMode=yes \
     "$ssh_target" 'python3 - /workspace/desktopctl' \
     < tests/e2e/remote_managed_local.py && \
   ssh -i "$ssh_key" -o HostKeyAlias="$instance_id" \
     -o StrictHostKeyChecking=accept-new -o BatchMode=yes \
     "$ssh_target" 'python3 - /workspace/desktopctl' \
     < tests/e2e/remote_daily.py; then
  bin/desktopctl --config "$candidate_config" --profile marka terminate "$local_id"
else
  printf 'Local smoke failed; retain desktop %s for diagnosis.\n' "$local_id" >&2
  exit 1
fi
)
```

Retain a failed desktop for diagnosis, then terminate that exact ID. Record
the candidate AMI, local desktop ID, both PASS labels, and termination in the
release evidence. Do not promote if this local check fails or remains uncleared.

If a provider session probe fails, inspect the retained desktop before
cleanup. Cloud-init writes provider credentials to
`/home/ubuntu/.config/bridgectl/agents.env`; the separate
`~/.config/environment.d/desktop-secrets.conf` is not the provider credential
file. Check whether the expected key names are present without displaying
values, then inspect bridgectl service and provider errors locally. Check
credential freshness as well as presence. When both `agents.env` and
`desktop-secrets.conf` contain a Claude token, the latter overrides the former
for the Bridge service and the live probe. The daily probe verifies Bridge
provider inventory and Codex and Claude session lifecycles, then challenges
both providers through their noninteractive CLIs. Bridge's interactive
`--no-tty` attach emits terminal control data and is not a reliable
line-oriented answer channel. Claude structured mode additionally requires an
optional agent SDK that this AMI does not install, so the lifecycle check uses
interactive mode. A binary version probe alone does not prove
that a live provider can answer. Keep a failed state as failed even when a
later manual command succeeds, and run a fresh smoke scenario after fixing it.

## 4. Promote the same image

Run the promotion gate first without `--apply`, then apply the reviewed plan.
Supply the **actual** account, release version, AMI ID, and two state paths:

```bash
bash scripts/promote-ami.sh --profile marka --account-id ACCOUNT_ID \
  --region us-east-2 --ami AMI_ID --version VERSION \
  --components-state /path/to/components/state.json \
  --lifecycle-state /path/to/lifecycle/state.json

bash scripts/promote-ami.sh --profile marka --account-id ACCOUNT_ID \
  --region us-east-2 --ami AMI_ID --version VERSION \
  --components-state /path/to/components/state.json \
  --lifecycle-state /path/to/lifecycle/state.json --apply
```

The gate checks account ownership, a private available AMI, version and shared
tags (including the helper SHA-256 matching its recipient-visible shared tag),
regional AMI public-sharing access, and two distinct passing, cleaned-up
E2E runs for that image. If regional AMI Block Public Access is enabled, review
the account setting separately with the account owner; the promotion command
does not change it. It adds
public launch permission and verifies `Public=true`. Confirm discovery with
`bash scripts/public-amis.sh list --profile marka --regions us-east-2` and a
fresh `desktopctl ami list`. A consumer with an explicit `active_ami` pin will
continue using that pin until it is updated; an unpinned consumer follows the
newest public image in its major version lane.

`ami build --public` builds a **new** image and must not be used to promote a
private candidate that was already tested. To release in another region, copy
the candidate, run both scenarios against that regional AMI ID, and promote
that ID separately.

## Recovery and improvement notes

If a newly public image fails after promotion, remove its public launch
permission to stop new launches, restore the intended consumer pin or previous
public AMI, and diagnose existing desktops separately. Retain previous AMIs for
rollback; use `scripts/public-amis.sh prune` in preview mode before later
cleanup. Do not delete an AMI used by a running or stopped desktop.

Record each release's tag, package job URLs, candidate ID and region, both
state paths, promotion result, and any failed step in the release PR or run
record. Add durable corrections to this runbook in a follow-up PR. Never put
credentials, raw provider output, or agent transcripts in that record.
