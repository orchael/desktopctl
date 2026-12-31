# Product Requirements Document — desktopctl

## Overview

`desktopctl` manages a fleet of remote servers that act as persistent AI coding desktops. Each desktop is a browser-accessible Linux environment designed primarily for AI coding agents such as Codex, Claude, and Gemini, while still allowing human operator access for supervision and debugging. Local builds write `bin/desktopctl`; release archives contain `desktopctl`.

The product is not an orchestrator for arbitrary repo agents. The product is the desktop fleet itself: provisioning it, securing it, connecting to it, and keeping it useful for real application development work.

---

## Problem

AI coding agents are most useful when they run inside stable, long-lived development environments with real tools, real repositories, real browsers, and enough compute to build and test applications. Local laptops are often the wrong place to run that workload:

- They are resource-constrained.
- They are hard to standardize.
- They are inconvenient to access remotely.
- They create friction when switching between projects or machine contexts.
- They blur the boundary between operator machine state and agent machine state.

Generic VMs solve only part of the problem. A useful AI coding desktop needs:

- browser-accessible desktop access for human supervision
- a consistent Linux GUI environment
- agent runtime management
- project and repo bootstrap rules
- persistent state across stop/start cycles
- a clear security boundary for access, secrets, and repo scope

`desktopctl` exists to provide that environment as a managed fleet rather than a one-off manual server setup.

---

## Goals

1. Provision and manage a fleet of persistent remote desktops intended for AI-assisted software development.
2. Make desktop creation operator-driven through a CLI-first workflow.
3. Provide browser-based desktop access by default, with SSH available for debugging and recovery.
4. Standardize each desktop on the `novnc-desktop` substrate using the Elementary desktop environment.
5. Install and configure `bridgectl` on every desktop so AI agents can be launched and supervised in a consistent way.
6. Ensure every desktop includes the baseline developer toolchain: `git`, `docker`, `nvim`, and `tmux`.
7. Support multiple repositories per desktop, with the constraint that all repos on a given desktop must belong to the same GitHub organization or the same personal account.
8. Preserve desktop state across stop/start lifecycle operations.
9. Keep the product operable by a single primary operator in v1 without blocking future authenticated access for external users.

---

## Non-Goals

- Building a general multi-repo orchestration control plane.
- Making Slack or Discord the primary control surface.
- Building a polished multi-tenant SaaS product in v1.
- Supporting multiple cloud providers in the first release.
- Providing ephemeral-by-default desktops in v1.
- Running unrelated workloads outside the AI coding desktop use case.
- Solving broad organization-wide IAM and RBAC in the initial release.

---

## Users

### Primary user

The primary v1 user is the operator: you. The operator creates desktops, assigns repos, connects through the browser, debugs over SSH when needed, and manages lifecycle operations.

### Secondary users

External users may need access to the application surface later, but they are not the primary workflow in v1. The system must not assume a single hardcoded local user forever, but full multi-user product design is deferred.

---

## Product Shape

`desktopctl` is a fleet manager for remote AI coding desktops.

Each managed desktop includes:

- a remote Ubuntu host
- `novnc-desktop` configured with the `elementary` desktop type
- browser-accessible desktop access via noVNC over HTTPS
- SSH access for debugging
- `bridgectl` for agent runtime management
- local developer tooling (`git`, `docker`, `nvim`, `tmux`)
- one workspace mounted at `/workspace`, either on the desktop's root EBS volume or on an optional separately managed EFS workspace
- a human-readable desktop name for operator workflows, in addition to the generated fleet identifier

The desktop is the unit of compute management. A desktop may be stopped and later resumed with its
state intact. When EFS workspace mode is used, workspace storage is a separately named resource with
its own lifecycle and may survive desktop termination.

---

## Operator Workflow

1. The operator invokes an `desktopctl` CLI command to create a new desktop.
2. The CLI accepts the desktop profile, target GitHub owner, optional repository list to clone into the workspace, and optional desktop/workspace names.
3. The system provisions a remote host and configures it with `novnc-desktop`, `bridgectl`, and the standard toolchain.
4. The system returns the desktop identifier, browser access URL, and SSH connection details.
5. The operator opens the browser URL to access the desktop and may use SSH for debugging when needed.
6. The operator uses the desktop to run AI coding agents and work against one or more repositories in the allowed owner scope.
7. The operator can stop the desktop while preserving state, then start it again later.
8. The operator can terminate the desktop when it is no longer needed.
9. If the desktop was attached to an EFS workspace, the operator can create a replacement desktop and attach the same named workspace after the prior desktop releases it.

---

## Functional Requirements

### FR-1 — Desktop lifecycle

| ID | Requirement |
| --- | --- |
| FR-1.1 | The system must provide a CLI-first interface for creating, listing, inspecting, starting, stopping, and terminating desktops. |
| FR-1.2 | Creating a desktop must provision a remote server and prepare it for browser-based desktop access and AI agent execution. |
| FR-1.3 | Stopping a hibernation-enabled desktop must preserve disk and RAM. Unsupported Spot and nested-virtualization desktops power-stop, preserving EBS data but not RAM or running processes. |
| FR-1.4 | Starting a previously hibernated desktop must restore access to the same persisted workspace with in-memory process state intact. |
| FR-1.5 | Terminating a desktop must permanently destroy its compute resources and attached state. |
| FR-1.6 | Fleet listing must hide terminated desktop records by default while allowing operators to include them explicitly. |
| FR-1.7 | Operators must be able to preview and purge terminated desktop records from fleet metadata. |
| FR-1.8 | Desktops must support an optional human-readable name that is unique within the selected environment. |
| FR-1.9 | Operators may park an eligible EFS desktop after a read-only preview and explicit confirmation; listing and status must expose `parked` without treating it as a hibernated `stopped` desktop. |
| FR-1.10 | `unpark` must restore the same logical desktop ID and name on a new EC2 instance; `start` must direct parked desktops to `unpark`. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-1.1 | `desktopctl create --github-owner <owner> --json` exits 0 and returns `desktop_id`, `novnc_url`, and `ssh_target` | `TestFR1_CreateOutput` |
| AC-1.2 | DynamoDB `lifecycle_state` is `ready` immediately after create completes | `TestFR1_StateReady` |
| AC-1.3 | `desktopctl list --json` output includes the created desktop ID | `TestFR1_List` |
| AC-1.4 | `desktopctl status <id> --json` returns all required fields: id, state, hostname, novnc_url, ssh_target, github_owner, instance_id, stack_name | `TestFR1_StatusFields` |
| AC-1.5 | `desktopctl stop <id>` exits 0 and transitions `lifecycle_state` to `stopped`; it hibernates only when EC2 reports hibernation configured | `TestFR7_01_Stop`, `TestShouldHibernate` |
| AC-1.6 | `desktopctl start <id>` exits 0 and transitions `lifecycle_state` back to `ready` | `TestFR7_02_Start` |
| AC-1.7 | After `desktopctl terminate <id>`, the desktop no longer appears in `list` output | TestMain cleanup |
| AC-1.8 | `create` without `--github-owner` fails with a clear error message | `TestFR1_CreateRejectsWithoutOwner` |
| AC-1.9 | `desktopctl list --all` includes terminated desktop records | Unit and manual CLI verification |
| AC-1.10 | `desktopctl purge --dry-run` previews terminated records without deleting them | Unit and manual CLI verification |
| AC-1.11 | `desktopctl park <id> --dry-run` shows the instance, root volume ID and size, EFS workspace, and discarded local state without a fleet write | Unit and live validation |
| AC-1.12 | `desktopctl list` and `desktopctl status <id>` show `parked`; `start <id>` directs the operator to `unpark` | Unit and live validation |
| AC-1.11 | `desktopctl purge` deletes terminated records and reports the number deleted | Unit and manual CLI verification |
| AC-1.12 | `desktopctl create --name orchael-factory-dev --preview` records and displays the requested desktop name without changing the generated `desktop_id` contract | Unit and manual CLI verification |

### FR-2 — Desktop access

| ID | Requirement |
| --- | --- |
| FR-2.1 | Every desktop must expose a browser-accessible noVNC session over HTTPS. |
| FR-2.2 | Every desktop must expose SSH connectivity for operator debugging and recovery workflows. |
| FR-2.3 | Browser access is the primary access path; SSH is a secondary operational path. |
| FR-2.4 | The system must return both the browser URL and SSH connection details after desktop creation. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-2.1 | HTTPS GET to `novnc_url` (port 8443) returns a non-5xx response within 5 minutes of creation | `TestFR2_NoVNCHTTPSReachable` |
| AC-2.2 | TCP connection to `hostname:22` succeeds within 3 minutes of creation | `TestFR2_SSHPortReachable` |
| AC-2.3 | SSH key authentication to `ubuntu@hostname` succeeds | `TestFR2_SSHAuthentication` |
| AC-2.4 | `create --json` output contains both `novnc_url` (HTTPS, port 8443) and `ssh_target` (`ubuntu@…`) | `TestFR1_CreateOutput` |

### FR-3 — Desktop substrate

| ID | Requirement |
| --- | --- |
| FR-3.1 | Every managed desktop must use `novnc-desktop` as the browser desktop substrate. |
| FR-3.2 | `novnc-desktop` must be configured to use the `elementary` desktop environment for `desktopctl` managed hosts. |
| FR-3.3 | Failure to provision the required desktop substrate must fail desktop creation clearly rather than producing a partially usable desktop. |
| FR-3.4 | Runtime cloud-init must persist a secret-free bootstrap lifecycle artifact with `running`, `succeeded`, or `failed` state and useful timestamps. |
| FR-3.5 | `desktopctl doctor` must report the persisted bootstrap state and remain backward compatible with desktops created before the artifact existed. |
| FR-3.6 | CloudWatch monitoring is optional: an inactive agent must be reported as a non-blocking warning with actionable service diagnostics rather than making an otherwise healthy desktop fail doctor. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-3.1 | `systemctl is-active novnc-desktop` returns `active` via SSH | `TestFR3_NoVNCServiceActive` |
| AC-3.2 | `systemctl is-active nginx` returns `active` (noVNC HTTPS proxy) | `TestFR3_NginxServiceActive` |
| AC-3.3 | Port 8443 has a listening process (confirmed by `ss -tlnp`) | `TestFR3_NoVNCListening` |
| AC-3.4 | Pantheon greeter package or xsession desktop file for elementary is present | `TestFR3_ElementaryDesktopEnvironment` |
| AC-3.5 | A desktop that fails provisioning enters `failed` state, not `ready` | TestMain: `waitForState` fails cleanly |
| AC-3.6 | Rendered cloud-init writes `running` before runtime setup and atomically records `succeeded` or `failed` from a lifecycle watcher | Unit and static cloud-init validation |
| AC-3.7 | Doctor reports bootstrap `running` as a warning, `succeeded` as passing, and `failed` as failing with the cloud-init log location | Unit and live desktop validation |
| AC-3.8 | A missing or malformed bootstrap lifecycle artifact is a non-blocking warning for backward compatibility | Unit tests |
| AC-3.9 | An inactive CloudWatch agent reports `LoadState`, `ActiveState`, `SubState`, `Result`, and `ExecMainStatus` as a warning; SSH transport and other required checks still determine overall health | Unit and live desktop validation |

### FR-4 — Agent runtime

| ID | Requirement |
| --- | --- |
| FR-4.1 | Every desktop must install and configure `bridgectl`. |
| FR-4.2 | `bridgectl` must be the standard mechanism for launching and supervising AI agent processes on a desktop. |
| FR-4.3 | The managed desktop environment must support at least Codex, Claude, and Gemini as intended bridge-managed agent providers. |
| FR-4.4 | The fleet manager must surface enough connection or status information for the operator to verify that the bridge is running on the desktop. |
| FR-4.5 | The fleet manager must support remote agent control by creating an authenticated tunnel from the operator machine to the desktop-local `bridgectl` endpoint. |
| FR-4.6 | `bridgectl` must not be exposed directly to the public internet in v1. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-4.1 | `systemctl --user is-active bridgectl` returns `active` via SSH | `TestFR4_BridgeServiceActive` |
| AC-4.2 | Bridge listens on `127.0.0.1:9445`, not `0.0.0.0:9445` | `TestFR4_BridgeLocalhostOnly` |
| AC-4.3 | `desktopctl agent <id> status` completes without error | `TestFR4_AgentStatusCommand` |
| AC-4.4 | `desktopctl agent <id> providers` output includes codex, claude, and gemini | `TestFR4_AgentProvidersCommand` |

### FR-5 — Base toolchain

| ID | Requirement |
| --- | --- |
| FR-5.1 | Every desktop must include `git`. |
| FR-5.2 | Every desktop must include `docker`. |
| FR-5.3 | Every desktop must include `nvim`. |
| FR-5.4 | Every desktop must include `tmux`. |
| FR-5.5 | The base toolchain must be present before a desktop is reported ready. |
| FR-5.6 | Repository Go modules, CI/release builds, and container builds must use Go 1.26. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-5.1 | `which git && git --version` exits 0 via SSH | `TestFR5_GitInstalled` |
| AC-5.2 | `which docker && docker --version` exits 0 and `docker info` succeeds as ubuntu user | `TestFR5_DockerInstalled`, `TestFR5_DockerDaemonActive` |
| AC-5.3 | `which nvim && nvim --version` exits 0 via SSH | `TestFR5_NvimInstalled` |
| AC-5.4 | `which tmux && tmux -V` exits 0 via SSH | `TestFR5_TmuxInstalled` |
| AC-5.5 | All four tools resolve via `which git docker nvim tmux` in a single SSH call | `TestFR5_AllToolsOnPath` |
| AC-5.6 | Desktop is in state `ready` only after all tools are confirmed present (desktop tested is already ready) | Implied by all AC-5.x tests running against a ready fixture |
| AC-5.8 | Every first-party `go.mod` requires Go 1.26, GitHub Actions derives its Go version from the root module, and container/AMI builds use Go 1.26 | Static configuration validation |

### FR-6 — Workspace and repository policy

| ID | Requirement |
| --- | --- |
| FR-6.1 | A desktop may contain multiple Git repositories in its workspace. |
| FR-6.2 | All repositories assigned to a desktop must belong to a single GitHub organization or a single GitHub personal account. |
| FR-6.3 | Desktop creation must require the caller to specify the GitHub owner boundary for that desktop. |
| FR-6.4 | The system must reject attempts to attach or clone repositories from a different owner into an existing desktop-managed workspace. |
| FR-6.5 | Automatic checkout into a standard workspace location must be supported during desktop creation when repositories are provided. |
| FR-6.6 | Multiple named workspaces may exist for the same GitHub owner and repository set so an operator can maintain independent states, for example `orchael-factory-dev` and `orchael-factory-update`. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-6.1 | Each repo URL passed to `create` is present under `/workspace/<repo-name>` on the desktop | `TestFR6_ReposPresent` |
| AC-6.2 | Each `/workspace/<repo-name>` is a valid git repository (`git rev-parse HEAD` exits 0) | `TestFR6_WorkspaceIsGitRepo` |
| AC-6.3 | Git remote URL for each cloned repo contains the desktop's GitHub owner | `TestFR6_WorkspaceOwnerBoundary` |
| AC-6.4 | `create --preview` with repos from two different owners exits non-zero with an error | `TestFR6_MixedOwnerRejected` |
| AC-6.5 | `create --preview` with a non-GitHub repo URL exits non-zero | `TestFR6_NonGitHubRepoRejected` |
| AC-6.6 | `create` without `--github-owner` exits non-zero | `TestFR1_CreateRejectsWithoutOwner` |
| AC-6.7 | Two EFS workspaces with the same GitHub owner and repo list can be created under different workspace names and report distinct attachment state | Unit and live acceptance |

### FR-7 — Persistence

| ID | Requirement |
| --- | --- |
| FR-7.1 | EBS-backed filesystem state must persist across stop/start. RAM state persists only for desktops configured for EC2 hibernation. |
| FR-7.2 | Installed tools, checked-out repositories, editor state, and agent workspace artifacts must remain available after restart unless explicitly deleted by the operator. |
| FR-7.3 | Persistence semantics apply to normal desktop lifecycle operations, not to terminated desktops. |
| FR-7.4 | Hibernation-capable on-demand desktops and Spot desktops with a verified AMI, supported instance type, and less than 150 GiB RAM must launch with EC2 hibernation enabled and an encrypted root EBS volume. Nested-virtualization desktops must disable hibernation. |
| FR-7.5 | The root EBS volume must default to 100 GiB for normal desktops and 200 GiB for mobile/AVD desktops to accommodate OS, applications, swap, and the in-memory RAM dump written during hibernation. Explicit CLI and configuration volume sizes override these defaults. |
| FR-7.6 | An operator may resize an existing on-demand desktop to a different EC2 instance type while preserving its root EBS volume and fleet identity. |
| FR-7.7 | Resize operations must power-stop the instance before changing instance type; RAM hibernation state is not preserved during resize. |
| FR-7.8 | Resize must reject incompatible nested-virtualization target instance families and Spot desktops until Spot resize semantics are explicitly supported. |
| FR-7.9 | The default workspace storage mode must remain local root EBS at `/workspace`; EFS-backed `/workspace` must be opt-in. |
| FR-7.10 | When a desktop is created with an EFS workspace, `/workspace` must be mounted from the selected EFS access point or directory before repository checkout and readiness checks run. |
| FR-7.11 | Terminating a desktop attached to an EFS workspace must destroy desktop compute resources without deleting the separately managed EFS file system or workspace directory unless the operator explicitly requests workspace deletion. |
| FR-7.12 | An EFS desktop may be parked: its instance and root EBS volume are removed, while the logical desktop record and exclusive EFS workspace claim remain. RAM and all machine-local state are discarded. |
| FR-7.13 | Unparking must use a versioned, non-secret copy of the original launch settings, provision a new instance with the same logical desktop ID and EFS workspace, and report ready only after host and workspace checks pass. |
| FR-7.14 | EFS desktops with disposable AVDs may park only after explicit consent to discard guest state; unpark must recreate the configured AVDs on an appropriately configured replacement instance. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-7.1 | After `stop` + `start`, each cloned repo is still present under `/workspace/<repo-name>` | `TestFR7_03_WorkspacePersists` |
| AC-7.2 | After `stop` + `start`, all base toolchain commands (`git`, `docker`, `nvim`, `tmux`) remain on PATH | `TestFR7_04_ToolsPersist` |
| AC-7.3 | After `stop`, `lifecycle_state` is `stopped`; after `start`, it is `ready` | `TestFR7_01_Stop`, `TestFR7_02_Start` |
| AC-7.4 | The root EBS volume is encrypted; Spot hibernation requires an AMI tagged `HibernationVerified=true` and an eligible instance type | Infrastructure review and live stop/start test |
| AC-7.5 | Normal desktops default to 100 GiB and mobile/AVD desktops to 200 GiB; `--volume-size` overrides `desktop.volume_size`, which overrides the defaults | `TestDefaultVolumeSizes`, `TestResolveVolumeSize`; manual CLI verification |
| AC-7.6 | `desktopctl resize --help` exits 0 and describes `--instance-type` | Unit/smoke help verification |
| AC-7.7 | Resize validation rejects empty, unchanged, Spot, and nested-virtualization-incompatible target instance types | Unit tests |
| AC-7.8 | `desktopctl create --workspace-mode local --preview` keeps `/workspace` on the desktop root EBS volume | Unit/smoke help verification |
| AC-7.9 | `desktopctl create --workspace-mode efs --workspace-name orchael-factory-dev --preview` configures `/workspace` as an EFS mount and preserves the named workspace after desktop termination | Unit and live acceptance |
| AC-7.10 | `park --dry-run` names the exact root volume and EFS workspace without a write; park rejects local workspaces and requires `--recreate-avds` for desktops with disposable AVDs | Unit and live validation |
| AC-7.13 | An EFS desktop with saved AVD definitions may opt in to discard device data; unpark recreates the AVDs on a replacement instance with nested virtualization enabled and checks their presence before reporting ready | Unit and live validation |
| AC-7.11 | Park confirms root volume deletion before setting `parked`; unpark retains the logical ID and EFS data but uses a new EC2 instance | Unit and live validation |
| AC-7.12 | Terminating a parked desktop releases its workspace claim without deleting EFS data | Unit and live validation |

### FR-8 — External access posture

| ID | Requirement |
| --- | --- |
| FR-8.1 | v1 may optimize for a single operator workflow. |
| FR-8.2 | The system architecture must not assume that only one human can ever access the application surface. |
| FR-8.3 | Future authenticated access for external users must be possible without redesigning the desktop lifecycle model. |

*FR-8 requirements are architectural constraints verified by design review, not integration tests.*

### FR-9 — Pre-baked AMI with Packer

| ID | Requirement |
| --- | --- |
| FR-9.1 | The system must support building per-region machine images with the base toolchain pre-installed using Packer. |
| FR-9.2 | The AMI build process must build once in the first selected region and copy the resulting image to other selected regions so all regions receive identical toolchain versions. |
| FR-9.3 | Private build AMI IDs must be persisted in operator config (`config.yaml`) and used by subsequent desktop creates. Public publisher builds must print the regional IDs without requiring an existing desktopctl foundation or config, and may update active pins in an explicitly supplied config. |
| FR-9.4 | Cloud-init user-data must be reduced to runtime-only concerns: secret injection, workspace setup, and repository cloning. |
| FR-9.5 | The default base AMI must be built from Ubuntu 24.04 LTS (Noble); a hibernation-capable build may use an explicitly selected Ubuntu 22.04 LTS (Jammy) noVNC base. The image must pre-install: `docker`, `git`, `nvim`, `tmux`, `uv`, `go`, `brew` (Linuxbrew), `helm`, Bilge, and Ballast v6.0 (from release archives with pinned versions and SHA-256 digests), `tfenv` (via Linuxbrew) with Terraform 1.16.5 installed and selected for `ubuntu`, `bridgectl` (pinned version). The bake must set up Ballast's user SDLC guidance, management skill, and local MCP server for the `ubuntu` user's Claude, native Codex, and bridgectl Codex home. When a selected desktop profile replaces the native Codex config, cloud-init must restore Ballast's MCP entry after profile installation. Cloud-init must not update Ballast. Bilge cleanup runs only when an operator requests it. |
| FR-9.5a | The base AMI must install and register pinned Pilot MCP for the `ubuntu` user's Claude, native Codex, and bridgectl Codex home with live desktop display access. All Pilot MCP tools must be approved in those clients. Cloud-init must register Pilot on older images and restore it after a selected desktop profile. |
| FR-9.6 | A CLI command `desktopctl ami build` must invoke Packer. Private builds update `config.yaml` and AMI history with resulting IDs per region; public builds print the IDs, skip AMI history, and update config only when explicitly supplied. |
| FR-9.7 | Desktop creation must prefer pre-baked AMI IDs from config over the hardcoded default Ubuntu AMI map. Before an applied create writes a fleet record or runs Pulumi, it must verify the selected regional AMI exists and is available, including IDs supplied by `--ami` or active config. |
| FR-9.8 | Both the pre-baked AMI and cloud-init fallback must create the native ubuntu Codex home (`/home/ubuntu/.codex`) as an ubuntu-owned `0700` directory before Codex can initialize it under a permissive login umask. |
| FR-9.9 | The pre-baked AMI must provide an ubuntu-owned, pinned, non-interactive terminal workflow: NvChad using Catppuccin, GitHub CLI and Git editor `vim`, `EDITOR`, `VISUAL`, and `GIT_EDITOR` set to `vim` for new desktop sessions, tmux using the approved key bindings and enabled plugins, automatic session restore, and guarded gitmux status integration. Existing user-managed Neovim or tmux configuration must not be replaced. The cloud-init fallback must not install or configure this workflow. |
| FR-9.10 | Both the pre-baked AMI and cloud-init must set `check_for_update_on_startup = false` in bridgectl's Codex home (`/home/ubuntu/.config/bridgectl/codex-home/config.toml`) before Codex sessions start. Provisioning must preserve existing valid TOML settings, reject unsafe paths, and be idempotent. The desktop CLI doctor and AMI doctor must report a missing or incorrect setting. Codex version upgrades are delivered through the pinned bridgectl provider runtime. |
| FR-9.11 | New pre-baked AMIs must install a pinned Playwright package and its matching Chromium and headless browser with Linux dependencies in a shared, readable browser directory. Login sessions and systemd-launched agents must receive `PLAYWRIGHT_BROWSERS_PATH`. The bake must launch headless Chromium as `ubuntu` without downloading a browser. Projects retain their own matching Playwright dependency; other revisions may need their own browser install. Existing desktops gain this capability only after replacement with the new AMI. |
| FR-9.12 | The pre-baked AMI must install a pinned stable Visual Studio Code package from Microsoft's signed apt repository and expose its desktop launcher. The build must verify the package version, CLI binary, and launcher entry. |
| FR-9.13 | Public AMIs must be named `desktopctl-v<CLI major>-<UTC YYYYMMDD>-<build timestamp>` and retain the full CLI and desktop web versions as tags. Automatic public image discovery must select only the running CLI's major version unless config sets `desktop.public_ami_major` or pins `desktop.active_ami.<region>`. |
| FR-9.14 | Operators must have a regional public AMI build, list, and deletion script. Deletion must preview by default and verify the AWS account, publisher ownership, image name, management tag, active config pin, and live instance use before removal. |
| FR-9.15 | Interactive and scripted setup must configure trusted public AMI publisher account `819363892004` by default, allow another 12-digit account or an explicit empty value for scripted setup, persist an explicit discovery disable across later setup runs, and preserve explicit AMI pins as higher priority than discovery. |
| FR-9.16 | New pre-baked Elementary AMIs must provide Terminal and Google Chrome icons on the desktop surface, and open both applications once on the first graphical session. Subsequent logins must keep the icons without reopening the applications automatically. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-9.1 | `desktopctl ami build --help` exits 0 and mentions packer or ami | `TestFR9_AMIBuildCommandExists` |
| AC-9.2 | `desktopctl ami list --help` exits 0 | `TestFR9_AMIListCommandExists` |
| AC-9.3 | `create --preview --ami <id>` output references the provided AMI ID | `TestFR9_CreateAMIFlagOverride` |
| AC-9.4 | Full `ami build` succeeds and config is updated (gated on `DESKTOPCTL_RUN_AMI_BUILD=true`) | `TestFR9_AMIBuildFull` |
| AC-9.5 | The AMI playbook verifies the pinned Helm release archive checksum before installation and fails if the installed version differs from the configured pin | `TestAMIPlaybookInstallsPinnedHelmArchive`, `TestAMIConfigurationPinsHelmVersion` |
| AC-9.6 | The AMI playbook and rendered cloud-init both enforce a private native Codex home | `TestAMIPlaybookCreatesPrivateCodexHome`, `TestRenderCloudInit_createsPrivateCodexHome` |
| AC-9.7 | `sudo -u ubuntu -H nvim --headless '+qa'` exits successfully without an interactive bootstrap prompt and the effective NvChad theme is Catppuccin | Static role validation and live AMI integration test |
| AC-9.8 | `sudo -u ubuntu -H gh config get editor` and `git config --global core.editor` print `vim`; new desktop login sessions expose `EDITOR=vim`, `VISUAL=vim`, and `GIT_EDITOR=vim`; managed terminal files and plugin directories are owned by `ubuntu:ubuntu` | Static playbook validation and live AMI integration test |
| AC-9.9 | A detached tmux session starts with the approved `C-a`, split, reload, login-shell, clipboard, renumbering, UTF-8, vi-copy, Catppuccin, CPU, application, session, resurrect, continuum, and gitmux behavior, while intentionally disabled options remain disabled | Static role validation and live AMI integration test |
| AC-9.10 | Re-running the terminal-workflow role is idempotent for managed files and skips pre-existing unmarked Neovim or tmux configuration without replacing it | Role task tests and Ansible idempotence validation |
| AC-9.11 | The AMI bake verifies the pinned Ballast v6.0 release archive and installed version, and verifies the `ubuntu` user's Claude and Codex SDLC guidance, management skill, and MCP entries; cloud-init leaves the pinned version intact | Static configuration and cloud-init tests; live AMI build |
| AC-9.11a | The AMI bake and cloud-init configure Pilot for both Codex homes and Claude with or without a profile, preserve other MCP servers, and approve all Pilot tools | `TestPilotMCPSetupPreservesOtherServersAndApprovesTools`, `TestRenderCloudInitConfiguresPilotWithAndWithoutProfile`; live desktop agent smoke |
| AC-9.12 | New AMI and fallback desktops have the Codex update check disabled, while existing settings survive repeated provisioning | `TestAMIPlaybookConfiguresCodexUpdateCheck`, `TestRenderCloudInit_configuresCodexUpdateCheck`, `TestCodexHomeConfigScript` |
| AC-9.13 | Both doctors report when the bridgectl Codex home setting is absent or enabled | `TestAMIDoctorChecksCodexUpdateSetting`, `TestBridgectlCheckers_returnsExpectedChecks` |
| AC-9.14 | Packer pins and records the supported Playwright version; the AMI provisions its matching Chromium and headless binaries in a shared path readable by `ubuntu`, and propagates that path to interactive and systemd sessions | Static configuration test and live AMI validation |
| AC-9.15 | As `ubuntu`, a project-local test using the supported version launches headless Chromium with network/browser downloads disabled and no sudo or browser installation at test time | AMI bake smoke and live desktop test |
| AC-9.16 | The AMI build downloads the exact pinned Microsoft `code` package from its apt repository, verifies its SHA-256 before installing with apt, verifies the installed version and its packaged `com.microsoft.VSCode.desktop` launcher, and a desktop launched from the AMI can start VS Code from the graphical session | `TestAMIPlaybookInstallsPinnedVSCode`, `TestFR9_VSCodeInstalled`; live graphical validation after AMI build |
| AC-9.17 | The AMI playbook installs `tfenv` through Linuxbrew, installs the configured Terraform version, selects it as the `ubuntu` user's default, and verifies the Terraform CLI reports the configured version | `TestAMIPlaybookInstallsTfenvWithHomebrew`, `TestAMIConfigurationPinsTerraformVersion`, `TestFR9_TerraformInstalled`; live AMI build |
| AC-9.18 | A `0.7.0` CLI discovers only public `desktopctl-v0-*` images by default; a configured major or exact active AMI overrides that choice, and Packer receives the CLI major and UTC build date | `TestPublicAMINamePattern`, `TestRunPassesMajorAndUTCDate`; live image discovery after publication |
| AC-9.19 | The public AMI script builds once in the first selected region without a config or foundation, copies to the others, and previews pruning without mutation; it rejects unmanaged images and images used by running or stopped instances | `scripts/public_amis_test.py`, `TestPublicAMIBuildSkipsStoreAndConfig`; live read-only list and prune preview |
| AC-9.20 | A fresh graphical session shows Terminal and Google Chrome desktop shortcuts that launch their installed applications on double-click without an executable-file prompt, and opens one window for each when the window manager is ready; a later login retries only an application whose launch failed | `TestAMIPlaybookConfiguresDesktopLaunchers`, `TestFirstDesktopSessionOpensAppsOnce`, `TestFirstDesktopSessionRetriesOnlyFailedApp`, `TestFirstDesktopSessionRetriesWhenWindowManagerBecomesReady`; live graphical validation after AMI build |
| AC-9.21 | An applied create with a missing or pending AMI fails before any fleet record or Pulumi update and reports the AMI ID, region, and how to use the active image | `TestRequireAvailableCreateAMI`; live create preflight against a missing AMI |

### FR-11 — GitHub developer tooling

| ID | Requirement |
| --- | --- |
| FR-11.1 | Every desktop must have the `gh` CLI installed and on PATH. |
| FR-11.2 | `gh` must be pre-authenticated for the desktop's configured GitHub owner at first boot, using the same GitHub PAT already provisioned for repository cloning. |
| FR-11.3 | `git` must be configured with a commit identity (`user.name` and `user.email`) so that commits created on the desktop are attributed correctly. |
| FR-11.4 | The developer must be able to create and manage pull requests from the desktop (`gh pr create`, `gh pr list`, `gh pr merge`). |
| FR-11.5 | The developer must be able to view and inspect GitHub Actions workflow runs from the desktop (`gh run list`, `gh run view`). |
| FR-11.6 | The developer must be able to retrieve failing Actions log output from the desktop (`gh run view --log-failed`). |
| FR-11.7 | `python3` must be installed and on PATH to support scripted GitHub health checks that use Python for JSON parsing and date arithmetic. |
| FR-11.8 | The developer must be able to access GitHub security APIs from the desktop: Dependabot alerts, code-scanning alerts, and secret-scanning alerts via `gh api`. |
| FR-11.9 | The developer must be able to inspect and merge Dependabot PRs from the desktop, including auto-merge of safe minor/patch upgrades. |
| FR-11.10 | The developer must be able to inspect branch protection rules and repository rulesets via `gh api` from the desktop. |
| FR-11.11 | The developer must be able to push commits and branches to GitHub from the desktop without re-entering credentials. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-11.1 | `which gh && gh --version` exits 0 via SSH | `TestFR11_GHInstalled` |
| AC-11.2 | `gh auth status` exits 0 and reports an authenticated account | `TestFR11_GHAuthStatus` |
| AC-11.3 | `git config --global user.name` returns a non-empty value via SSH | `TestFR11_GitIdentityName` |
| AC-11.4 | `git config --global user.email` returns a non-empty value via SSH | `TestFR11_GitIdentityEmail` |
| AC-11.5 | `which python3 && python3 --version` exits 0 via SSH | `TestFR11_Python3Installed` |
| AC-11.6 | `gh pr list --help` exits 0 | `TestFR11_GHPRList` |
| AC-11.7 | `gh run list --limit 1 --json status,conclusion` exits 0 (or returns empty array for repos with no runs) | `TestFR11_GHRunList` |
| AC-11.8 | `gh api /repos/OWNER/REPO/dependabot/alerts?state=open\&per_page=1` exits 0 or returns HTTP 403 (enabled but no admin access) rather than HTTP 404 (not enabled) | `TestFR11_DependabotAPIReachable` |
| AC-11.9 | `gh api /repos/OWNER/REPO/code-scanning/alerts?state=open\&per_page=1` exits 0 or returns HTTP 403 | `TestFR11_CodeScanningAPIReachable` |
| AC-11.10 | `gh api /repos/OWNER/REPO/secret-scanning/alerts?state=open\&per_page=1` exits 0 or returns HTTP 403 | `TestFR11_SecretScanningAPIReachable` |
| AC-11.11 | `gh api /repos/OWNER/REPO/branches/main/protection` exits 0 or returns HTTP 403 | `TestFR11_BranchProtectionAPIReachable` |
| AC-11.12 | `git push --dry-run` succeeds against the cloned workspace repo without credential prompts | `TestFR11_GitPushCredentials` |

### FR-12 — EFS-backed workspaces

| ID | Requirement |
| --- | --- |
| FR-12.1 | The system must support separately managed AWS EFS workspaces that can be created, listed, inspected, and deleted independently from desktop EC2 instances. |
| FR-12.2 | EFS workspaces must have stable operator-provided names that are unique within an environment and GitHub owner boundary. |
| FR-12.3 | A desktop may attach one existing EFS workspace as `/workspace` during create. |
| FR-12.4 | The system must reject attaching an EFS workspace that is already attached to another non-terminated desktop. |
| FR-12.5 | The system must record EFS workspace metadata, including workspace name, storage mode, file system ID, access point ID or directory path, GitHub owner, repository list, attachment desktop ID, attachment state, created time, and updated time. |
| FR-12.6 | EFS workspace detach must occur on desktop stop or terminate only after the desktop no longer has active compute using the mount. |
| FR-12.7 | EFS workspace deletion must require an explicit command and must fail while the workspace is attached to any active desktop. |
| FR-12.8 | Existing local `/workspace` behavior must continue to work without requiring EFS permissions, EFS configuration, or workspace-management commands. |
| FR-12.9 | The system must create one shared encrypted EFS file system per environment, for example one for `dev`, with each named workspace isolated by an access point or directory under that file system. |
| FR-12.10 | EFS workspaces must be bound to the GitHub owner and current exact repository set recorded in workspace metadata. |
| FR-12.11 | EFS workspace resources must be provisioned immediately during `workspace create`, not deferred until the first desktop attach. |
| FR-12.12 | AWS Backup must be enabled by default for the shared environment EFS file system. |
| FR-12.13 | EFS workspace repo membership may be changed only while the workspace is detached; add/remove commands must fail while any desktop holds the attachment lock. |
| FR-12.14 | Removing a repo from EFS workspace metadata must not delete the existing checkout directory or files from the retained EFS workspace. |

**Acceptance criteria:**

| ID | Criterion | Integration test |
| --- | --- | --- |
| AC-12.1 | `desktopctl workspace create --name orchael-factory-dev --github-owner orchael --repo orchael/desktopctl --json` returns a workspace record with `workspace_mode=efs` and no attached desktop | New unit and live acceptance |
| AC-12.2 | `desktopctl create --name orchael-factory-dev --workspace-mode efs --workspace-name orchael-factory-dev --json` returns a ready desktop whose `workspace_path` is `/workspace` and whose metadata references the EFS workspace | New unit and live acceptance |
| AC-12.3 | A second `create` against the same attached EFS workspace fails before provisioning a new EC2 instance | New unit test |
| AC-12.4 | After terminating an EFS-backed desktop, the workspace record remains listable and can be attached to a replacement desktop | Live acceptance |
| AC-12.5 | Deleting an attached EFS workspace fails with a clear error; deleting a detached EFS workspace requires an explicit workspace delete command | Unit and manual CLI verification |
| AC-12.6 | Two EFS workspaces for the same repo set, for example `orchael-factory-dev` and `orchael-factory-update`, remain isolated and attach independently | Live acceptance |
| AC-12.7 | Foundation provisioning creates or verifies one encrypted EFS file system for the selected environment and enables AWS Backup by default | Infrastructure review and live acceptance |
| AC-12.8 | `workspace create` provisions the workspace access point or directory immediately and rejects later attachment with a different repo set | Unit and live acceptance |
| AC-12.9 | `workspace add-repo` and `workspace remove-repo` update the repo fingerprint for detached workspaces and fail clearly for attached workspaces | Unit and manual CLI verification |
| AC-12.10 | `workspace create` accepts multiple repositories and sends EFS access point tags that satisfy AWS tag value constraints while retaining the exact repository set in workspace metadata | Unit and live acceptance |

---

## Security Requirements

### SR-1 — Desktop access security

- SSH (port 22) is exposed via security group rules, restricted to configured `operator_cidr`.
- noVNC HTTPS (port 8443) is accessible from anywhere via Route53 DNS and TLS. The DNS-backed foundation security group also permits TCP 443 and operator-selected additional TCP ports, but those rules do not configure listeners or TLS certificates.
- `create --allow-port` attaches a desktop-owned security group for the selected additional public TCP ports, without opening those ports on other desktops. The group is removed with the desktop stack.
- HTTP port 80 is available for ACME challenges and temporary testing.

### SR-2 — Secret handling

- Secrets must not be baked into machine images.
- Agent provider credentials must be injected at runtime through a secure secret-management mechanism.
- Secrets must not be emitted in fleet-manager logs, agent logs, or browser-access bootstrap output.

### SR-3 — Workspace boundary

- Repo policy enforcement must prevent a managed desktop workspace from mixing repositories from multiple GitHub owners.
- Desktop provisioning and repo bootstrap actions must validate the requested owner boundary before cloning repositories.

### SR-4 — Future user access

- External-user access, when implemented, must layer on top of authenticated application access rather than direct unauthenticated desktop URLs.
- Full RBAC is deferred, but the architecture must leave room for per-user or per-role authorization later.

**v1 decision (deferred):** v1 is single-operator only. Future access will require an authentication gateway in front of port 8443 (e.g. OAuth2 proxy, Cloudflare Access, or a purpose-built auth service). The desktop lifecycle model does not change — auth is a layer inserted in front of nginx. The nginx routing layout established in Plan 16 (`/`, `/novnc/`, `/api/`) must remain compatible with a future `auth_request` directive or proxy insertion at the root without restructuring.

---

## Non-Functional Requirements

| ID | Requirement |
| --- | --- |
| NFR-1 | Desktops must be long-lived and operationally stable enough for ongoing application development, not just smoke-test sessions. |
| NFR-2 | Desktop creation must be repeatable and automatable through the CLI. |
| NFR-3 | Provisioning failures must be diagnosable through clear lifecycle status and operator-visible errors. |
| NFR-4 | The fleet manager must treat browser access as a first-class capability, not an afterthought. |
| NFR-5 | The product must standardize the desktop baseline so agents behave consistently across desktops. |
| NFR-6 | The system should prefer simple lifecycle semantics: create, inspect, start, stop, terminate. |

---

## MVP Scope

The MVP includes:

- CLI-driven desktop creation and lifecycle management
- AWS as the first cloud provider target for remote hosts
- Pulumi-managed AWS infrastructure with an S3 DIY backend for Pulumi state
- DynamoDB-backed fleet metadata for fast desktop lookup and lifecycle status
- persistent desktop state
- browser access via `novnc-desktop`
- `elementary` desktop environment
- SSH debugging access
- `bridgectl` installation and runtime enablement
- remote agent control through a CLI-managed tunnel to `bridgectl`
- baseline toolchain installation: `git`, `docker`, `nvim`, `tmux`
- multi-repo workspace support under a single GitHub owner boundary

The MVP does not include:

- Slack or Discord control
- generalized multi-agent orchestration across many repos
- rich multi-user product workflows
- non-persistent desktop classes
- multi-cloud support

---

## Assumptions

- The initial infrastructure target is AWS-backed remote hosts, carried forward from the prior project direction.
- Managed desktops run on Ubuntu 24.04 LTS (Noble) hosts compatible with `novnc-desktop` and the required toolchain.
- `desktopctl` will reuse existing first-party components rather than reimplementing noVNC desktop provisioning or agent process supervision from scratch.

If any of these assumptions are wrong, the PRD should be updated before implementation work proceeds.

---

## Acceptance Criteria

1. An operator can run a CLI command to create a new desktop and receives a desktop ID, browser URL, and SSH connection details.
2. The created desktop is reachable in a browser through the `novnc-desktop` interface using the Elementary desktop environment.
3. The created desktop has `git`, `docker`, `nvim`, and `tmux` installed and usable.
4. `bridgectl` is installed, running, and available as the desktop’s standard agent runtime.
5. The operator can control a desktop's AI agents remotely through a CLI-managed tunnel to `bridgectl`.
6. A desktop can be created with multiple repositories checked out into its workspace when all repositories belong to the same GitHub organization or personal account.
7. A request that mixes repositories from different GitHub owners is rejected before the desktop is reported ready.
8. After stopping and restarting a desktop, the workspace contents and prior desktop state remain present.
9. After terminating a default local-workspace desktop, the desktop and its persisted state are no longer recoverable through normal lifecycle operations.
10. After terminating an EFS-backed desktop, the desktop compute is removed and the named EFS workspace remains recoverable until explicitly deleted.

---

## Build Risks and Implementation Decisions

The following items are likely to cause implementation churn or security gaps if they remain implicit.

### State ownership

The PRD requires persistent desktops, but persistence must be defined at the infrastructure layer.
The default architecture treats the EC2 instance plus its root EBS volume as the persisted desktop
unit. Stop hibernates a configured instance, saving RAM to the encrypted root volume; start resumes it. Spot instances without a verified AMI and nested-virtualization instances power-stop and start with fresh process state.
Terminate destroys the instance and volume unless snapshot support is explicitly added later.
For an EFS desktop, `park` also destroys that instance and volume but retains the logical
desktop record in `parked` and keeps the workspace claim. `unpark` recreates compute from
the saved launch settings and remounts `/workspace`. It has the startup time of a new
instance, unlike `start`, and does not recover RAM, the home directory, packages installed
after the AMI was built, or other files outside `/workspace`.

EC2 hibernation requires two immutable launch-time settings: `Hibernation: true` and an encrypted root EBS volume. These cannot be enabled on existing instances. The desktop Pulumi stack enables Spot hibernation only for AMIs verified by a live test and tagged `HibernationVerified=true`, eligible instance types, and Linux instances with less than 150 GiB RAM. Nested-virtualization instances use normal stops. Operators must recreate eligible existing desktops to gain hibernation support.

EFS workspace mode deliberately splits workspace persistence from desktop compute persistence. In
that mode, `/workspace` is backed by a separately managed EFS file system access point or directory,
and termination removes compute while leaving the named workspace intact. RAM, GUI session state,
system packages, Docker layers outside `/workspace`, and files outside `/workspace` still belong to
the desktop instance lifecycle unless another persistence mechanism is added.

The EFS storage topology is one encrypted file system per environment, with named workspaces isolated
under that file system. Workspace creation provisions the backing access point or directory
immediately, binds it to the requested GitHub owner and exact repo set, and enables AWS Backup for the
environment EFS file system by default.

### Pulumi backend bootstrap

Pulumi can store state in an S3 DIY backend, but the backend bucket still needs to exist before S3-backed stacks can use it. The implementation needs a bootstrap step that creates or verifies the S3 state bucket and DynamoDB fleet table before Pulumi-managed desktop stacks run.

### Pulumi stack topology

One large infrastructure state for the full fleet will make individual desktop lifecycle operations risky over time. The architecture should separate foundation infrastructure from per-desktop Pulumi stacks so one desktop can be previewed, updated, stopped, or destroyed without touching unrelated desktops.

### Fleet metadata

Pulumi state should remain the source of truth for cloud resources, but it is not the right query layer for fast fleet listing, workflow state, or failed-provisioning diagnostics. The implementation should use DynamoDB as the fleet metadata store for desktop records, lifecycle state, hostnames, owner boundaries, and last readiness results.

EFS workspace attachment state must also be queryable outside Pulumi state so `create` can reject
double attachment before provisioning EC2 resources. The attachment record should be updated
transactionally with desktop lifecycle transitions where possible, and reconciliation commands should
be able to clear stale attachments after failed provisioning or manual AWS cleanup.

### DNS and TLS

Browser-accessible desktops require a public Route 53 zone selected by each
installation. The CLI creates or reuses that zone and prints its name servers
for delegation at the parent domain's DNS provider. Foundation apply, desktop
creation, and desktop start must verify that public NS resolution matches the
assigned Route 53 name servers before launching DNS-backed desktops. Each
desktop receives `<desktop-id>.<selected-zone>` and a Certbot certificate.
Desktop record creation and refresh must use the pinned hosted zone ID so a
second hosted zone with the same name cannot receive those records.
An explicitly requested no-DNS installation uses only `<desktop-id>` as its
display hostname, skips Certbot and public browser URLs, and uses an SSM tunnel
for SSH.

### Access control

The PRD says external-user access must remain possible but does not define v1 auth. v1 should protect noVNC through `novnc-desktop` signed access URLs and restrict SSH by key pair and security group. Full user accounts, invitation flows, and RBAC remain future work.

### Secrets and provider credentials

`bridgectl` needs provider credentials for Codex, Claude, and Gemini. The PRD intentionally forbids baking secrets into images, but the implementation still needs a delivery path. v1 should use AWS SSM Parameter Store or Secrets Manager references passed during provisioning, then render local bridge environment files on the desktop with restrictive permissions.

The operator workflow must support updating the owner-scoped agent credential secret after initial setup without overwriting unrelated provider keys. In addition to API keys, the agent secret may carry Codex ChatGPT auth as `CODEX_AUTH` from a local Codex `auth.json` file and Claude Code long-lived auth as `CLAUDE_CODE_OAUTH_TOKEN` from the operator-provided setup-token output.

#### Codex credential lifecycle and end-to-end validation

- AUTH-1: Prefer existing desktop-local Codex account credentials, then bootstrap account credentials from `CODEX_AUTH`, then API-key authentication. Each desktop owns a private mutable auth cache seeded from the configured secret; starting another session or restarting the bridge must not restore an unchanged seed over refreshed credentials. Credentials must not be stored in the shared EFS workspace.
- AUTH-2: Explicit `secrets reload` re-fetches both the configured agent secret and additional desktop secrets. It replaces the active credential snapshot, invalidates the previous managed Codex auth cache, and restarts the bridge and its provider processes so no active process continues using the old credentials. Reload must report retrieval or restart failures, preserve the previous files on retrieval failure, and never print credential values.
- AUTH-2a: The operator auth-update script must preserve every unmodified secret key and fail closed when an existing JSON `SecretString` cannot be read. Only an explicit Secrets Manager `ResourceNotFoundException` may select secret creation; missing/non-string values, network, authorization, authentication, throttling, and other failures must not write a partial replacement. The script may optionally reload a named desktop after the secret update and must propagate reload failure.
- AUTH-2b: The configured agent secret is a bridge-only credential source: its values are written only to `~/.config/bridgectl/agents.env` and must not be copied into `~/.config/environment.d/desktop-secrets.conf` or `~/.desktop-secrets`. Additional desktop secrets populate only the desktop-wide environment files. Initial provisioning and explicit reload must preserve this boundary, including when both secret classes define the same key. Human-readable desktop status must show a tracked configured agent path as `Agent secret` and exclude it from the desktop-wide `Secrets` line. Doctor must require desktop-wide secret files only when at least one additional desktop secret is tracked. Secret operations with no tracked agent source must preserve an existing `agents.env`; explicitly removing a tracked agent source must clear it.
- AUTH-3: Codex session health checks must validate the effective session environment. Different explicit Codex homes must not share a cached directory accidentally.
- AUTH-4: Updated `secrets add`, `remove`, and `reload` clients must coordinate across operator machines per desktop and fail fast when another secret operation is active. Coordination spans reading the authoritative path list, remote rotation, and persistence. Interrupted rotations require an explicit `secrets reload` to reconcile the desktop with fleet metadata; stale clients must not commit over a newer operation. Reload validates credential structure, private cache paths, and the loaded bridge service before changing files or stopping sessions.
- AUTH-4a: Before reading or staging credential surfaces, reload must validate every output path and its ancestors from the desktop home downward. Existing directories must be real, user-owned, and not group/other writable; readable `0755` directories are allowed without changing their modes. Reject symlinks, shared NFS/EFS storage (including file-level mounts), and unsafe existing output files. Missing directories may be created privately only after all preflight checks pass. Rejection must leave files, directory modes, caches, and services unchanged.
- AUTH-4b: Successful reload must preserve the existing safe mode of `.bashrc` when adding the shell-source hook; credential snapshots remain private. In-memory desktop records must isolate all slice fields from caller mutations on create, read/list, update, and secret-operation snapshots.
- AUTH-4c: A present empty or whitespace-only `CODEX_AUTH` string in the merged replacement snapshot must fail preflight without changing credential files, caches, shell configuration, or services, even if an API key is also supplied. An absent `CODEX_AUTH` remains valid for API-key-only rotation; operators must remove the seed key rather than blank it to disable that source.
- AUTH-4d: Coordinated secret operations must return an allowlisted, non-secret failure category for known preflight and runtime failures. Raw child stdout, stderr, commands, paths supplied through secrets, and credential values must remain suppressed.
- AUTH-5: Pin the managed desktop `bridgectl` package to release `v1.14.2` in both the default Packer variables and CLI cloud-init expectation. Tests must keep these pins synchronized. Verify the release package digest before rollout. Pre-baked AMIs must be rebuilt with the matching package so new desktops can enroll in the Bridge production control plane; this change does not upgrade existing desktops, replace their standalone bridgectl configuration, or remove the E2E runner's explicit branch-binary override.
- AUTH-5a: Managed desktops run only the `bridgectl.service` user unit, which supplies desktop configuration and credentials. Image builds and cloud-init must mask the package's `bridge.service` user unit so it cannot start a second server after a package install or upgrade. Operators upgrading an existing desktop must restart `bridgectl.service` to load the new executable; installation alone does not restart it.
- AUTH-5b: When `agent.bridge_enrollment_secret` is configured, desktop creation must fetch that separate AWS Secrets Manager JSON secret and run `bridgectl login --non-interactive` as `ubuntu` after `bridgectl.service` starts. The conventional opt-in secret name is `/desktopctl/<environment>/<aws-region>/<github-owner>/bridgectl`; desktopctl does not create it automatically. `create --bridge-enrollment-secret` overrides the configured path for one desktop; an explicit empty value disables enrollment. The fleet restore metadata must retain the secret's canonical ARN so later desktop secret additions can reject aliases even after the enrollment secret is retired. The machine credential must be passed only to the login process, never copied to provider or desktop-wide environment files, shell startup, or the long-running service. An enrollment failure must emit a warning and allow desktop bootstrap and readiness to continue while preserving the local service for diagnosis. Existing unconfigured desktops remain standalone.
- AUTH-5c: Unpark must allow `--bridge-enrollment-secret` to replace a saved Bridge secret path after an enrollment key expires or is consumed. The override must be validated and saved under the restore operation before provisioning, so it remains the effective path even if bootstrap or readiness later fails. An explicit empty value disables enrollment. The saved override becomes the default for later unpark operations.
- E2E-1: A reusable opt-in AWS E2E runner creates a uniquely named retained EFS workspace and desktop for this checkout's repository (default from the Git remote; currently `orchael/desktopctl`), waits for readiness, and executes selectable scenarios. The Codex auth scenario exercises real bridge authentication and validates credential persistence and explicit reload.
- E2E-2: Successful runs terminate their desktop before deleting their workspace. Failed runs retain resources and report their identifiers. A keep-resources option also retains successful runs; a reuse option runs scenarios on those same resources for debugging. Cleanup may target only resources recorded as created by the runner.

Operators must also be able to manage per-desktop injected secret references after creation. Adding a secret path should validate that the AWS Secrets Manager secret exists, inject all configured desktop secrets, and persist the updated fleet metadata. Removing a secret path should rewrite the desktop environment files without the removed secret, clear those files when no configured secrets remain, and persist the updated fleet metadata. Reloading should re-fetch the currently configured fleet secret list without changing it.

### Repository authentication

Repo cloning requires GitHub credentials. v1 uses a fine-scoped GitHub PAT stored in AWS secret storage and scoped to the configured owner. A GitHub App should replace the PAT after the first smoke path is working.

### Remote agent control

The operator needs remote control of agents running inside each desktop. v1 should keep `bridgectl` bound to localhost on the desktop and create a short-lived SSH or AWS SSM port-forward from the operator machine when remote control is requested. A private-network bridge endpoint with mTLS can be added later if a long-running control plane needs direct access.

### Desktop readiness

The PRD says the desktop is reported ready after provisioning, but readiness must be concrete. v1 readiness should require SSH reachable, HTTPS noVNC reachable, `novnc-auth` token generation working, Docker active, `bridgectl` active, and the requested repositories present under the workspace.

### Elementary support

`novnc-desktop` treats Elementary/Pantheon support as best-effort. This PRD requires Elementary as the standard desktop, so implementation must either pin a known-good Ubuntu/Pantheon combination or downgrade the requirement to a preferred desktop with Openbox fallback. Leaving this unresolved can break automated provisioning.

### Cost and cleanup

Persistent desktops imply ongoing cloud cost. Failed desktop creation should leave the instance running by default for debugging until `doctor` is useful. Automated idle shutdown, budgets, and cost alerts can follow after MVP.
The final installation cleanup removes the configured Route 53 hosted zone
after all desktop records are gone, using the saved hosted zone ID and name.
It must reject zones with remaining non-default records and leave deletion of
the parent NS delegation to the external DNS provider.
A recreated foundation must choose a fresh operator credentials secret name
when an earlier installation still occupies the default name, including while
that earlier secret is scheduled for deletion. Its new IAM credentials must
not be written into the earlier installation's secret.

### Pre-baked AMI provisioning

Desktop provisioning performance is critical for interactive operator workflows. `desktopctl`
uses pre-baked AMIs built with Packer so package installation and toolchain setup do not run during
desktop creation. This reduces boot time and removes package-install failures from the runtime path.

The `desktopctl ami build` command invokes Packer once in the first selected region and copies the resulting AMI to the remaining regions.
Version pins are maintained in `packer/variables.pkrvars.hcl`, and resulting AMI IDs are stored in
`config.yaml`. The baked image includes the baseline development toolchain, `novnc-desktop`, and
`bridgectl`. Cloud-init is reduced to runtime-only steps: TLS certificate generation via
certbot, nginx reverse-proxy configuration, secret injection, workspace setup, and repository cloning. Additional desktop applications such as `ai-agent-browser` and
`android-emulator-webapp` can be added to the image when they become required by a shipped workflow.

| ID | Acceptance criterion |
| --- | --- |
| AMI-GCLOUD-1 | The pre-baked Ubuntu AMI includes the Google Cloud CLI from Google's signed apt repository, and the image build verifies that `gcloud` runs. |
| AMI-GCLOUD-2 | The AMI contains no Google Cloud user credentials or selected account/project; each desktop user authenticates after provisioning. |

---

## Desktop profiles

An operator may select a desktop setup profile with `desktop.profile` in
`~/.config/desktopctl/config.yaml`; `create --desktop-profile` overrides that default for one
desktop. The reference format is `owner/repository[:subdirectory]`. An empty
selection keeps the standard desktop setup. Profiles may configure any desktop
tool or user environment, not only AI agents.

`desktop.profile_secret` optionally names an AWS Secrets Manager JSON secret
containing environment variables for the configured profile. It is included only
when that profile is selected. `create --profile-secret` explicitly selects a
secret for an overridden profile. The secret is tracked with the desktop's
additional secrets, injected into its user environment before profile installation,
and included in later secret reloads. Profile repositories must contain no secret
values. A selected profile secret must exist before infrastructure is created.

| ID | Acceptance criterion |
| --- | --- |
| AP-1 | The CLI rejects malformed or unsafe profile references and a profile secret without a selected profile before creating infrastructure. |
| AP-2 | After GitHub SSH authentication, provisioning fetches the selected profile as the desktop user, verifies `profile.yaml` and `install.sh`, and runs the installer in the user's home before reporting readiness. |
| AP-3 | Create waits for the selected profile's cloud-init result before marking a desktop ready. A failed fetch or installer fails create and records a non-ready fleet state while retaining the instance for diagnosis. No GitHub token or private key is embedded in profile URLs or logs. |
| AP-4 | With no selected profile, provisioning follows the existing path. A per-desktop selection overrides the operator default. |
| AP-5 | The configured profile secret is injected only with its configured profile; an overridden profile receives only an explicitly selected profile secret. The path is tracked for reload and never rendered into `agents.env`. |

Desktop profiles may own user-level Codex and Claude configuration. They must not
rewrite project-owned configuration in workspace repositories. Existing
desktops require a separate profile application; editing operator config does
not change an already-created desktop.

Standard CLI-created desktops use managed provider defaults based on the
selected bridgectl package. A fresh local workspace with version 1.14.2 or
newer receives Claude Code folder trust before repository cloning; on a managed
AMI it also receives Codex workspace edits. Managed images with version
1.14.3 or newer enable verified Codex and exact Claude command review. These
review capabilities require an explicit decision for each eligible command;
desktop creation approves no command. Retained EFS workspaces, older images,
and execution hosts do not gain local workspace trust or edit permissions by
default. Local workspaces cannot currently be parked, and restores do not
inherit Codex edits or remote review.

---

## Public repository distribution

The source repository is `orchael/desktopctl`. Its Go module path is
`github.com/orchael/desktopctl`; nested Pulumi modules use the same repository
prefix. The desktop web runtime package is `@orchael/desktopctl` in GitHub
Packages. New installations use `desktopctl` CLI, tags, secrets, and AWS
resource names. Resources from earlier namespaces are not adopted automatically.

### Fresh environment and region identity

The operator config defaults to `$XDG_CONFIG_HOME/desktopctl/config.yaml` on
Linux, or `~/.config/desktopctl/config.yaml` when `XDG_CONFIG_HOME` is unset.
An explicit `--config` selects a separate file and must exist for operational
commands. New foundation stacks and tables are scoped by environment and AWS
region. A fresh bootstrap or foundation initialization refuses an existing
state bucket or fleet table unless an operator explicitly opts into reuse.
Production in ca-central-1 uses `config-ca-central-1.yaml` under the XDG config
directory. New users may discover a public desktopctl AMI from a configured,
trusted publisher account; publishing that AMI remains an operator step.

The control plane is built from this source and deployed by an operator. Release
automation must not publish its container images. Deployment instructions must
cover building both web and API image targets, supplying them to a registry
accessible by the target cluster, and installing the existing Helm chart with
explicit image repository and tag settings. Credentials remain outside source
control. Security reports must have a private route documented in `SECURITY.md`.

| ID | Acceptance criterion |
| --- | --- |
| PUB-1 | Go module declarations, first-party imports, and release version injection use `github.com/orchael/desktopctl`; README and agent metadata point to `orchael/desktopctl`. |
| PUB-2 | The desktop web package publishes as `@orchael/desktopctl`, and AMI/runtime installation references the same package. |
| PUB-3 | No GitHub Actions workflow publishes the control plane; the control plane guide gives reproducible web/API image build and Helm deployment steps. |
| PUB-4 | `SECURITY.md` tells researchers which versions are supported and how to report a vulnerability privately. |

## Desktops service boundary

`orchael/desktopctl` remains an independently usable open-source CLI and AWS desktop runtime. Its reusable provisioning and lifecycle code owns Pulumi programs, AWS credentials supplied by the caller, desktop infrastructure, bootstrap, profiles, and bridgectl installation. `orchael/desktops` owns SaaS identity, organizations, customer AWS connections, tenant data, and asynchronous job orchestration. Crew will call Desktops later; Bridge continues to own devices and sessions.

| ID | Acceptance criterion |
| --- | --- |
| BOUNDARY-1 | The repository documents its current components and classifies each important area as keep, move, refactor, or remove, without deleting working CLI behavior in the documentation change. |
| BOUNDARY-2 | The CLI and Desktops worker use one desktopctl provisioning implementation. The integration contract accepts temporary AWS AssumeRole credentials and stable desktop identity for retries. |
| BOUNDARY-3 | SaaS users, organizations, web authentication, tenant PostgreSQL records, and customer AWS account records live in Desktops. Existing control-plane functionality remains available until replacement is proven. |
| BOUNDARY-4 | Desktop bootstrap keeps its bridgectl installation seam; Desktops does not own Bridge session data. Crew integration is deferred. |
| BOUNDARY-5 | `create` accepts an explicit validated desktop ID for durable jobs; a repeated ID cannot silently create another desktop. Failure cleanup retains the fleet record when stack destruction fails. |
| BOUNDARY-6 | `aws validate` checks the effective AWS identity through STS, including temporary session credentials, without printing secrets; `destroy` is an alias of the established `terminate` lifecycle command. |
| BOUNDARY-7 | SaaS desktop bootstrap clones public GitHub repositories and profiles over HTTPS without operator credentials. Private sources require an explicitly selected customer GitHub secret, and public-only sources are checked anonymously before infrastructure is created. |
| BOUNDARY-8 | A nested-virtualization instance launched before Pulumi import is recorded in the fleet before waiting for it to run. Failed cleanup retains its identity. `destroy` reconciles instances by desktop and environment tags when the instance ID is missing, verifies termination, and retains a failed record when an unknown launch outcome cannot be reconciled. |

## Future Enhancements

- Authenticated external-user access to the application surface
- Per-desktop sharing and access control
- Multiple desktop profiles by compute class or GPU tier
- Snapshot, clone, or template support
- Deeper bridge health and session observability
- Web UI on top of the CLI-driven lifecycle engine
- Support for additional cloud or on-premise providers
- Automated CI/CD-driven AMI rebuilds when pinned component versions are updated
- WireGuard VPN support (FR-10): per-desktop server keys in SSM, peer management CLI (`add-peer`, `remove-peer`, `list-peers`, `show-config`), QR-code onboarding, live peer updates, health checks, and restricted network access through VPN tunnel
- Multi-desktop WireGuard mesh topology (peer-to-peer desktop connectivity)
- WireGuard server separate from desktop instance (shared bastion topology)
