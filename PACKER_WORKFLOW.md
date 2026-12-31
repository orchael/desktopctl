# Packer AMI Build Workflow

## Overview

`desktopctl` builds pre-baked Ubuntu desktop AMIs with Packer. The AMI contains the
stateless toolchain and services needed by every desktop. Cloud-init remains responsible for
runtime-only work: TLS certificates, secret injection, workspace setup, and repository cloning.

## Version Pins

Review `packer/variables.pkrvars.hcl` before building:

```hcl
bridgectl_version = "v1.13.2"
ballast_version   = "v6.0.0"
bilge_version     = "v2.2.4"
bilge_sha256      = "adf4c022a64b727d104ee1ccac3966f0731fca920053ae1b7c32c13feca1fb6c"
go_version        = "1.26.0"
uv_version        = "0.12.3"
```

Keep the bridge pin in sync with `BridgectlVersion` in `internal/provision/cloudinit.go`.
Rebuild the CLI and AMI together. New desktops use the selected AMI's
`ec2:SharedTag/BridgeVersion` tag (or the ordinary `BridgeVersion` tag for
older images owned by this account) for boot-time validation; saved restore specifications keep their original package
expectation when the CLI is upgraded. This does not upgrade existing desktops.
For an older shared AMI without a visible version tag, pass its installed
bridgectl Debian package version with `--bridge-package-version`.

The Packer build starts from the latest public `novnc-desktop-ubuntu-24.04-elementary-*` AMI in
each requested region. The resulting image adds Docker, GitHub CLI, Python, Go, uv, Homebrew,
Ansible, AWS CLI, neovim, Node.js, provider runtimes, a pinned `bridgectl` package, and
Bilge and Ballast from checksum-verified release archives.
For a hibernation-capable private image, pass a compatible Ubuntu 22.04 Elementary
noVNC AMI with `--base-ami`. The bake defaults to an `m6i.2xlarge` builder; set
`build_instance_type` in the Packer variables file to override it.
Packer tags new images `HibernationVerified=false`; `desktopctl ami build`
then adds `ec2:SharedTag/BridgeVersion` and
`ec2:SharedTag/HibernationVerified=false` to each resulting AMI before recording
or activating it. Public builds keep every regional image private until those
shared tags are visible, then grant public launch permission. Shared tags cannot
be applied to snapshots. First launch an on-demand
desktop from the image and confirm a live stop/start preserves the same in-memory
process. Then set both AMI tags to `true` with
`aws ec2 create-tags --resources <ami-id> --tags Key=HibernationVerified,Value=true Key=ec2:SharedTag/HibernationVerified,Value=true`
and test a Spot desktop. Spot desktops created from an unverified image use
interruption behavior `stop`.
The baked `/home/ubuntu/.config/bridgectl/config.yaml` sets
`persistence.db_path` to `/home/ubuntu/.config/bridgectl/sessions.db`.

## Build

Run from the repository root:

```bash
desktopctl ami build --regions us-east-2
```

Build multiple regions sequentially with a comma-separated list:

```bash
desktopctl ami build --regions us-east-1,us-west-2
```

The CLI initializes the Packer plugins once, then for each region:

1. Resolves the latest matching public `novnc-desktop` base AMI.
2. Runs the Packer build with the region-specific source AMI.
3. Parses `packer/manifest.json`.
4. Saves the AMI record to DynamoDB and marks it active in `config.yaml`.

Use `--base-ami <id>` to override source AMI lookup for a single-region build.

To publish an image that new users can launch without building their own AMI,
run the build with `--public` in the publisher account. Publish separately in
each region and verify EC2 reports `Public=true`. Users pin the publisher's AWS
account ID in `desktop.public_ami_owner`; `create` then selects the latest public
`desktopctl-*` image in its configured region. The [ca-central-1 guide](docs/CA_CENTRAL_MIGRATION.md)
records the initial regional image path.

## Verify

```bash
desktopctl ami list
desktopctl create --repo myorg/myrepo --preview
```

The preview must reference the active AMI ID. After creating a desktop, verify the baked tools:

```bash
desktopctl doctor <desktop-id>
desktopctl ssh <desktop-id> -- 'docker version && gh --version && go version'
desktopctl ssh <desktop-id> -- '/usr/local/bin/ballast --version'
desktopctl ssh <desktop-id> -- 'bilge --version && bilge scan'
```

When a desktop profile is selected, first-boot cloud-init runs `ballast setup`
after the profile installer for both `/home/ubuntu/.codex` and
`/home/ubuntu/.config/bridgectl/codex-home`. This restores the Ballast MCP entry
if the profile replaces Codex configuration while preserving its other MCP
servers. Verify `cloud-init status --long` reports `done` with no errors, then
run `ballast setup --status --target codex` with `CODEX_HOME` set to each path.
Both must report SDLC rules, the management skill at the baked version, and MCP
configured. Start a new Codex session to verify that it loads the MCP tool.

This post-profile repair is part of desktopctl's generated cloud-init user data.
Rebuild the desktopctl CLI and launch a fresh desktop to test a change to the
repair. Rebuild the AMI when the baked Ballast binary or setup changes.

The AMI also registers Pilot MCP 0.7.1 for Claude, native Codex, and bridgectl's
Codex home. Its shared setup gives Codex `default_tools_approval_mode = "approve"`
for the `pilot` server and adds `mcp__pilot__*` to Claude's user allow list.
Both registrations set `PILOT_HEADLESS=false`. The shared launcher preserves
an existing `DISPLAY` and otherwise uses desktopctl's live display detector, so
Pilot is available in every agent session and `browser_start` opens visible Chrome.
Cloud-init reapplies both on every desktop after the optional profile step. Check all registrations with
`sudo -u ubuntu /usr/local/bin/desktopctl-pilot-mcp-setup --home /home/ubuntu --status`
on a newly provisioned desktop, with or without a profile.
The AMI installs and verifies the pinned Pilot package during baking, so agent
startup uses the local binary. Older images without it fall back to downloading
the pinned package through `npx`. Start a new agent session after changing a
registration.

## Troubleshooting

Packer stops unattended-upgrades before Ansible runs and waits for dpkg locks to clear. If a
build fails:

1. Review the Packer and Ansible error output.
2. Confirm the version pins exist in `packer/variables.pkrvars.hcl`.
3. Confirm the matching public `novnc-desktop` base AMI exists in the requested region.
4. Re-run one region at a time with `--regions <region>` while diagnosing.

## File Locations

- Packer config: `packer/ubuntu-desktop.pkr.hcl`
- Packer variables: `packer/variables.pkrvars.hcl`
- Packer Ansible playbook: `packer/playbook.yml`
- Generated manifest: `packer/manifest.json`

## Local web inputs for private execution candidates

Build the CLI and desktop web artifacts from the same reviewed desktopctl
commit. Use the pinned Node and pnpm versions from the checkout. The
standard AMI build continues to install the released package from
GitHub Packages.

```bash
cd apps/desktop-web
corepack pnpm install --frozen-lockfile --registry=https://registry.npmjs.org
corepack pnpm run build
corepack pnpm run test
corepack pnpm pack --pack-destination "$artifact_dir"
cd ../..
```

Record the full source commit and the reviewed SHA-256 values of the CLI,
the packed tarball, and `apps/desktop-web/pnpm-lock.yaml`. Pass the reviewed
web inputs explicitly when invoking the private candidate build:

```bash
desktopctl ami build --regions "$region" --base-ami "$reviewed_base_ami" \
  --execution-v1-binary "$reviewed_cli" \
  --execution-v1-binary-sha256 "$reviewed_cli_sha256" \
  --execution-v1-binary-revision "$reviewed_commit" \
  --execution-bridge-package "$reviewed_bridge_deb" \
  --execution-bridge-package-sha256 "$reviewed_bridge_deb_sha256" \
  --execution-bridge-binary-sha256 "$reviewed_bridge_binary_sha256" \
  --execution-bridge-revision "$reviewed_bridge_commit" \
  --execution-bridge-version "$reviewed_bridge_deb_version" \
  --execution-web-package "$reviewed_package" \
  --execution-web-package-sha256 "$reviewed_package_sha256" \
  --execution-web-lockfile "$reviewed_lockfile" \
  --execution-web-lockfile-sha256 "$reviewed_lockfile_sha256" \
  --execution-web-revision "$reviewed_commit"
```

Use the exact Debian `Version` field for `--execution-bridge-version`. The
reviewed bridgectl package must include the existing provider installer and
support files. Build both binaries on Linux amd64 from clean Git checkouts
with VCS stamping enabled. Check `go version -m` for the expected full
revision and `vcs.modified=false` before recording artifact digests. The
packaged web source revision must equal the desktopctl binary's revision.

The CLI checks the desktopctl binary, Bridge package, and both web digests
before invoking Packer. The execution playbook checks the package digest and
exact Debian name, version and architecture before installation. Standard
desktop builds retain the signed apt repository and release pin.

The image build checks both installed executable digests, Go entry-point
identities, build architecture and clean source stamps. Both binaries must
implement `execution-image-capabilities` with `protocolVersion: 1`,
`bootstrapProfile: "execution-v1"` and `launchAvailable: false`. The
bridgectl capability additionally requires true booleans for `providerAdapter`,
`ownedWork`, `leaseFence` and `terminationReceipt`. These describe packaged
components. Runtime authority, containment and readiness are verified
separately. The current Bridge draft does not yet meet this bake contract.
The AMI tags and Packer manifest record both revisions, both executable
digests, the Bridge package digest, and the exact Bridge version.

The execution candidate must boot with systemd 254 or later and unified
cgroup v2. Fresh execution cloud-init delegates a subtree only to the
root-owned broker. Systemd places the broker in a `supervisor` subgroup of
`desktopctl-execution-broker.service`. The broker checks this exact
membership and the root-owned controls, then creates and removes an empty
test child before loading its authority or credentials. The dedicated work
unit sees cgroups read-only and receives no delegation. Cloud-init enables
only isolation preparation. The runtime still needs separately verified
atomic process placement, a shared lease gate, and a trusted termination
receipt. A standard public AMI follows the ordinary desktop profile and
cannot supply this private execution configuration.

The build host
checks both copied digests again and installs production dependencies
with pnpm 10.27.0, the frozen lockfile, and the public npm registry.
This path requires public registry access. Compare the recorded source
commit and digests with the Packer manifest and candidate AMI tags.
The source commit is supplied by the reviewer, so retain the build record
that associates it with the reviewed digests. Candidate launch remains
disabled.
