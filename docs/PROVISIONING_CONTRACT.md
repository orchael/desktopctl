# desktopctl worker contract (initial version)

`orchael/desktops` invokes the versioned `desktopctl` CLI from a background worker. This is the cross-language boundary: the worker does not implement AWS resources or Pulumi. The CLI still works independently for an operator. Desktops owns account records and durable job reconciliation. The worker image must build `./cmd/desktopctl` and set `DESKTOPCTL_BIN` to the resulting executable.

## Credentials and account identity

The worker first assumes the customer's role with AWS STS, checks that the returned account ID matches the selected connection, and starts a child process with `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, and `AWS_SESSION_TOKEN` in its environment. These are temporary session credentials. The worker must provide a minimal environment with no `AWS_PROFILE` and a desktopctl config whose `aws.profile` is empty. Both the AWS SDK and the Pulumi subprocess then consume the same temporary credentials. Do not place credentials in arguments, Pulumi config, stdout, run records, or a persisted config file. Refresh/reassume before expiry; a single session must last longer than the bounded operation or the worker must resume safely.

```sh
desktopctl --config /run/desktopctl/config.yaml --region ca-central-1 aws validate --account-id 123456789012 --json
```

`aws validate` uses STS `GetCallerIdentity` and returns `account_id`, `arn`, and `region`. The ARN identifies the temporary role session, not a stored customer key.

## Create and lifecycle

The worker assigns a stable `d-` plus eight lowercase hexadecimal character desktop ID before queueing. It records the ID and uses it for every attempt. `create --desktop-id` rejects an existing fleet record; DynamoDB also conditionally rejects concurrent record creation. On a Pulumi failure, the CLI destroys the attempted stack. If stack or prelaunched-instance cleanup fails, the fleet record stays failed so an automated retry cannot allocate another instance without operator reconciliation. On successful cleanup, the record is removed and the same ID may be retried. Desktops must lock one operation per desktop and inspect the stack and live instance before retrying after an interrupted process.

```sh
desktopctl --config /run/desktopctl/config.yaml --region ca-central-1 \
  create --desktop-id d-0123abcd --name test-desktop \
  --github-owner example --desktop-profile example/developer-profile \
  --instance-type t3.large --json

desktopctl --config /run/desktopctl/config.yaml status d-0123abcd --json
desktopctl --config /run/desktopctl/config.yaml stop d-0123abcd
desktopctl --config /run/desktopctl/config.yaml start d-0123abcd
desktopctl --config /run/desktopctl/config.yaml destroy d-0123abcd --force
```

`--profile` remains the AWS shared-profile flag for CLI compatibility. `--desktop-profile` is a repository reference; there is no built-in `developer` alias yet. `--instance-type` uses desktopctl's existing EC2 size model. `destroy` aliases `terminate`. The worker should consume `--json` output where available and persist an allowlisted diagnostic summary, not raw process logs that may contain operator-controlled values.

The CLI create path waits for cloud-init completion when a desktop profile or `--bootstrap-packages` is selected. The Desktops worker additionally checks the bridgectl binary and desktop service over SSM before reporting tenant `READY`. A subsequent extraction can put create, readiness, start, stop, and destroy behind one Go provisioning service shared by the CLI and job adapter.

## Configuration prerequisites

The standard CLI path requires desktopctl's Pulumi S3 backend, fleet DynamoDB table, foundation stack, Route53 zone, and a compatible AMI in the selected region. `bootstrap`, `init-foundation`, and AMI selection remain explicit operator steps for that path. The SaaS worker path below performs these steps through desktopctl without a DNS zone. The customer's AssumeRole policy must grant only the AWS actions those steps and the chosen lifecycle path require; see [AWS operator IAM](AWS_OPERATOR_IAM.md). An IAM role alone does not make the provisioning stack ready to run.

## AssumeRole SaaS mode

For customer accounts without a desktop DNS zone, set `saas_mode: true` and `saas_instance_profile_name` in the generated desktopctl config and use `init-foundation --saas`. This keeps the original CLI foundation behavior for existing operators while omitting Route53 lookup, inbound desktop ports, EFS resources used only by optional shared workspaces, and the foundation's long-lived operator IAM user/key/secret. `create --no-dns --bootstrap-packages --ami <novnc-desktop base AMI>` reuses the same Pulumi desktop program and cloud-init renderer, skips Route53 and operator GitHub secret setup, and installs agent packages at boot. A plain Ubuntu server AMI has no desktop service and cannot pass readiness. The base AMI must be launchable by the customer account in the selected region. The resulting hostname is a placeholder and is not a public session URL; Bridge enrollment remains the future remote-access seam.

With no GitHub secret, SaaS create checks each requested repository and selected desktop profile anonymously over HTTPS before provisioning, then clones them over HTTPS at boot. Private sources require `create --github-secret <customer-secret-path>`. This explicit secret must be readable in the customer account and contain the existing `github_token` and `ssh_private_key` JSON fields; desktopctl uses the SSH clone path for that mode. It never falls back to the operator's configured GitHub secret in SaaS mode.

The Desktops worker calls `bootstrap`, `init-foundation --saas`, then `create` with a stable ID. These commands are idempotent at the foundation and backend layers. The worker uses a per-organization state bucket and fleet table in the customer's account. Temporary credentials remain in the child-process environment. A customer role must permit the exact bootstrap, foundation, lifecycle, and SSM readiness APIs used by this path; the SaaS role template in Desktops owns that policy.

## Direct public SaaS noVNC

The SaaS foundation stays closed by default. Set `desktop.public_novnc: true` and `desktop.public_hostname` to the centrally managed DNS name to enable direct browser access. Pulumi manages TCP 8443 for token-authenticated noVNC and TCP 80 for ACME HTTP-01 validation; cloud-init installs matching UFW rules, obtains the desktop certificate, configures the native `/novnc/` path and access-token base URL, and enables certificate renewal on the desktop. Browser and WebSocket traffic go straight to that hostname, without a console proxy.

An orchestrator using this mode must call `create --defer-readiness`, publish the desktop A record after EC2 launch, and then verify cloud-init and desktop health before marking its job READY. This avoids waiting for a certificate while withholding the DNS record needed to issue it. The default CLI readiness behavior is unchanged. Use baked image packages without forcing `--bootstrap-packages` to avoid replacing the image's Docker CE packages with distribution packages.

## Crew execution workspace host command

The Linux desktopctl binary exposes an internal
`execution-workspace <prepare|status|cleanup>` command for invocation by the
authenticated host transport account. It accepts one bounded JSON object on
stdin and replies with JSON containing `protocolVersion: 1`. Every operation requires a Console `leaseId` and
positive `generation`; prepare additionally requires a GitHub
`repository` in owner/name form and a full lowercase `baseRevision` commit
SHA. It checks out the exact revision detached, using public HTTPS and no
credentials. Ready means the checkout succeeded and its HEAD matched at
preparation. It returns a stable `workspaceRef` and the bound revision.

A protected local state file and a host lock retain the highest generation and
reject stale or conflicting requests. Cleanup removes only the checkout named
for its fence and persists a tombstone before reuse. In particular, a cleanup
received before a delayed prepare prevents that prepare from creating a new
checkout. The host command leaves enrollment, daemon state, and existing
workspace mounts alone.

Console already has authenticated SSM invocation for bootstrap and access. The Console execution worker expects a released binary at
`/usr/local/bin/desktopctl` on the target desktop. The desktop image needs to
carry that binary before execution dispatch can be enabled. There is no supported private-repository credential path for this
command. Before reuse, the runtime must stop the previous execution and verify
process termination; directory cleanup alone cannot terminate a session or
isolate two processes running as the same host user. No existing SSM policy,
desktop bootstrap, or daemon configuration is changed by this command.

### Execution host startup

The bound execution CREATE plan includes the reviewed Debian `bridgeVersion`.
The launcher checks it against the private AMI's `BridgeVersion` tag and
renders the same exact version into cloud-init. A candidate with a different
package version is rejected before provisioning.

The `execution-v1` profile renders `desktopctl execution-host` and
`desktopctl execution-bridge-work <lease-id>` units. The host command requires
a root-owned `0600` configuration with the GitHub, agents, and Bridge references
under the same Dev owner and region. The work command requires the
`desktop-execution` UID and GID and kernel `NoNewPrivileges`.

The host obtains its Desktops HTTPS origin, exact instance ID and bearer
from root-owned `0600` `/etc/desktopctl/execution-authority.json`.
Provision that file only through the independently verified image authority.
The verifier must bind the bearer digest to the active lease generation and
instance isolation proof. It must keep the bearer out of cloud-init, SSM
parameters, and the run environment.

The broker calls `executionGitHostBegin` before the operation and
`executionGitHostFinish` after it returns successfully through the existing
worker callback endpoint. Both calls bind the exact published command digest
and a host attempt ID. A lost begin response does not authorize an effect.
The reservation blocks cleanup until host completion and exact terminal SSM
evidence agree. The execution profile remains preview-only until authority
installation and the Bridge work transport are verified.

The same boundary needs a Bridge provider transport that can consume the
existing `agents` secret from the protected side. The adapter selects supported
provider fields only. The work process must receive neither the secret document
nor GitHub, Bridge enrollment, or cloud credentials.

## Isolated Codex inference

The desktopctl host relay accepts HTTP `POST /v1/responses` on a dedicated
Unix listener supplied by the privileged launcher. It authenticates Linux
`SO_PEERCRED` against the dedicated `desktop-execution` UID. The launcher
supplies the approved model, workspace UUID and prepared lease generation.
Bridge must hold an authoritative provider fence for each call and cancel the
call context on lease loss. The relay confirms the persisted checkout matches
the exact repository and base revision before retrieving the account's
default `agents` secret. Only `OPENAI_API_KEY` is used, in the authorization
header of a fixed HTTPS request. The agent receives no provider credentials.

Codex app-server 0.166.0 supports a custom Responses provider over HTTP with
`requires_openai_auth=false`, `supports_websockets=false`, no `env_key` and
web search disabled. A completed turn with that configuration was verified
against a disposable loopback Responses fixture in an empty Codex home.
Bridge must supply a lease-private adapter from that HTTP endpoint to the
authenticated Unix socket. An ordinary shared loopback listener does not
authenticate the run identity. The production work entry point stays closed
until Bridge supplies that adapter and the held fence.

The bounded relay accepts text and local tool calls. It requires
`store:false` and `stream:true`, buffers the bounded response until a
successful completion, and rejects redirects, hosted tools and provider
error bodies. The trusted preflight uses a constant prompt and requires
completed text output. Provider capability alone does not establish runtime
readiness. The protected launcher must also verify the app-server path,
containment and termination contract.

The privileged fresh-host launcher calls
`RunFreshExecutionProvider(ctx, binding, fence, adapter, clientForRegion)`
after the workspace checkout is prepared. `binding` carries the lease ID,
generation, independent workspace UUID, repository, base revision, approved
model and dedicated run UID. The fence holds this exact binding for the
entire preflight, work session and cleanup. It must cancel its callback
context on expiry, release or loss of authoritative state. The existing Git
host authority is scoped to recorded Git operations.

The protected regional client selects the existing default `agents` secret.
The launcher receives only a fresh Unix socket path through the blocking
`adapter(ctx, unixSocket)` callback, after completed inference preflight.
The socket is owned by the run UID with mode `0600` inside a root-owned
directory with mode `0711`. The adapter must stop its private HTTP listener
and isolated work process on cancellation before returning. Desktopctl
closes and drains the relay and removes its socket and directory before
returning to the authority. This cleanup does not itself prove process-tree
termination. The existing work command stays unavailable until Bridge
provides both the adapter and shared authority.

## Protected process placement

The private execution image policy ties the reviewed AMI to the customer
account, approved profile, binary digests, and Bridge package identity.
Desktopctl rejects public execution candidates at bake and at CREATE. Packer
omits public launch permissions for the execution profile. Desktops also
requires the approved image owner to match the customer account and rejects
a public image or additional launch permissions. These are provenance and
admission controls. GitHub, agent, and Bridge enrollment credentials are
selected during fresh-host setup and are not image build inputs.

A credential-free public image can supply base operating system files. The
supported source is the separately reviewed public noVNC base. A normal
desktopctl public bake lacks the pinned execution artifact and receives no
execution admission under the current policy. Direct use of a public
execution image would require reviewed changes on both sides of CREATE
and equivalent image and host isolation evidence.

Desktopctl's staged Linux placement primitive requires the root broker's
protected delegated cgroup, no-new-privileges, the exact prepared workspace,
the dedicated run UID and GID, and a bounded synchronous local start gate.
`ProtectedRunBinding` carries the workspace, distinct workspace UUID, start
effect ID, session ID, attempt ID and command digest. For this proposed
launcher contract, the command digest hashes compact Go JSON of
`{"version":1,"argv":[...]}`, with the installed `/usr/bin/bridgectl`
entry point implicit. The gate must match these bytes and the complete
Desktops hold and lease identity using its protected journal.

The primitive creates an attempt-specific root-owned leaf, then uses
`clone3(CLONE_INTO_CGROUP)` through Go's `UseCgroupFD`. There is no
post-start migration fallback. The child receives only a fixed PATH and
HOME and no supplemental groups or inherited credential descriptors. The
leaf remains reserved on uncertain start. A leader exit alone is not
termination proof. The protected launcher still needs equivalent
mount and private network confinement for any direct child, a deployed
shared gate, and a trusted cgroup termination verifier before wiring the
primitive to a production entry point.
