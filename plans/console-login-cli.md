# Console login and hosted desktop commands

## Goal

Let a person sign in to an Orchael Console site from `desktopctl`, choose an organization and connected AWS account, then create, list, inspect, start, stop, and terminate desktops managed by that Console. Keep the existing `--config` workflow for independent operators.

## Current boundary

`desktopctl` loads a local YAML file during Cobra initialization and its lifecycle commands access DynamoDB, EC2, and Pulumi directly. Console (`orchael/desktops`) owns users, organizations, account connections, desired desktop state, and durable jobs. Its browser routes already enqueue create/start/stop/destroy work, but they require an Auth.js cookie. Existing bearer-token machine routes are read-only and use a service actor; they must not be repurposed for human CLI writes. The Console worker continues to run desktopctl with customer-scoped credentials. The user's CLI never receives customer AWS credentials, Pulumi state settings, worker tokens, or the worker's generated config.

## Proposed CLI contract

```text
desktopctl login --site https://console.orchael.com
desktopctl login --site https://console.orchael.dev
desktopctl auth status
desktopctl logout --site https://console.orchael.com
desktopctl context use --site https://console.orchael.com --organization my-org
desktopctl context show
desktopctl accounts list
desktopctl create --account <connection-id> --region us-east-2 --name work --instance-type t3.large --repo owner/repo
desktopctl list
desktopctl status <console-desktop-id> --json
desktopctl stop <console-desktop-id> --wait
desktopctl start <console-desktop-id> --wait
desktopctl terminate <console-desktop-id> --wait
```

`login` opens browser authorization and saves credentials for that site. `--site` is a global per-invocation hosted-mode selector; `context use` records the active site and organization and explicitly enables hosted mode for subsequent supported commands. An explicit `--config` selects local mode and never sends its contents to Console. Reject combinations that imply both modes, including hosted mode with `--profile` or `--region` as a global AWS override; use a create-scoped region. Never fall back to local AWS after a hosted authentication, authorization, or network failure. Preserve the local behavior of every command until the user explicitly selects a hosted context or passes `--site`.

Use the Console desktop UUID as the hosted command identifier and show it in create/list/status output. Show the underlying `desktopctl_id` only as diagnostic metadata. Do not silently interpret a local `d-...` ID as a Console desktop ID. `terminate` requests Console's `DESTROY` operation. Create and lifecycle commands return the queued desktop/run ID immediately; `--wait` polls a bounded status endpoint and exits nonzero on a terminal failure or timeout. The default can remain non-waiting so command execution reflects asynchronous Console jobs accurately.

## Authentication and site selection

1. Register a dedicated public CLI client for each ZITADEL environment. Use authorization code with PKCE and a loopback callback; if the provider's redirect registration cannot support that safely, use an explicitly enabled device authorization grant. The browser's existing Console login is not itself a CLI credential. Request only the Console API audience and human CLI scopes needed for this feature.
2. Console validates issuer, audience, signature, expiry, and the token's subject on every request. Map that subject to the existing Console user through an explicit account link or the established login identity; never identify users by email alone. Check current organization membership and action role on every request. Logout/revocation and membership removal must take effect without waiting for a long-lived CLI session to expire.
3. Fetch non-secret site metadata from a public, fixed versioned discovery endpoint before authentication. It advertises the site's canonical origin, OIDC issuer, public CLI client ID, supported authorization flow, API version, and available capabilities; it never returns credentials or tenant data. Require HTTPS for non-loopback sites, validate redirect targets and the expected issuer, and key cached credentials by canonical origin and issuer. Never forward a token to a different origin. Support explicit local development origins without weakening production TLS.
4. Store refresh credentials in the OS credential store when available, with an owner-only file fallback under the user state directory. Keep active site/organization metadata separate from tokens. Never print tokens, put them in flags, or persist them in `config.yaml`. Bound token lifetimes, refresh and HTTP timeouts, response sizes, retries, and polling. `logout` revokes the refresh credential where supported and clears local state.

## Console API contract

Add a versioned human CLI API under `/api/cli/v1`, separate from browser-cookie and machine-service routes. Return stable JSON fields and error codes. `/site` is public for first-time login and returns only the non-secret discovery fields above. Every other endpoint requires the human token and server-side authorization, then calls the same tenant-scoped service functions as the browser:

| Endpoint | Purpose |
| --- | --- |
| `GET /site` | Public discovery of the canonical origin, OIDC issuer, public client ID, authorization flow, API version, and capabilities. |
| `GET /me`, `GET /organizations` | Verify identity and choose a membership after login. |
| `GET /organizations/{org}/accounts` | List verified, usable customer account connections and available regions/capabilities. |
| `GET /organizations/{org}/desktops` and `GET /organizations/{org}/desktops/{id}` | List and inspect tenant desktops, including latest run state. |
| `POST /organizations/{org}/desktops` | Validate create input, require `Idempotency-Key`, enqueue a create job, return 202 with desktop and run IDs. |
| `POST /organizations/{org}/desktops/{id}/operations` | Enqueue `START`, `STOP`, or `DESTROY`, return 202 with run ID. |
| `GET /organizations/{org}/runs/{runId}` | Return bounded progress, terminal result, and safe diagnostic fields for `--wait`. |

Resolve `{org}` through membership-scoped slug or UUID lookup. A user with multiple organizations must select one; a single membership can be selected during login, but it remains an explicit saved context. Verify the account belongs to that organization, is ready, and supports the requested region before enqueueing. Preserve Console's existing input validation, state-transition rules, worker capability checks, and database tenant isolation. Add a stable request key for lifecycle operations as well as create so a retried CLI request cannot duplicate an operation after a lost response. Use 401 for invalid/expired identity, 403 for insufficient membership/role, 404 for inaccessible desktop, 409 for a state or idempotency conflict, and 429/5xx for retryable service conditions. Redact internal worker and cloud details from errors.

Expose a **catalog of choices**, not the generated worker YAML: organizations, verified account connections, supported regions/sizes/profiles, and allowed create options. The Console database and worker remain the source of truth for those values. The CLI can cache only non-secret display metadata briefly; mutations must be validated against current server state. Existing browser routes should share the same service validation so CLI and browser cannot drift.

## Delivery sequence

1. **Console contract and tests:** define `/api/cli/v1` schema and auth scopes; add public discovery and human-token validation and subject mapping; add fresh-login-from-empty-credential-store, membership, role, cross-tenant, revoked-token, and idempotency tests. Reuse browser service functions and add run status. This is the blocking dependency for a useful CLI.
2. **CLI auth and mode resolution:** refactor root initialization so `login`, `logout`, and hosted commands do not require or load an operator YAML file. Add site discovery, PKCE flow, secure credential storage, context selection, and explicit local/hosted precedence. Keep existing local command tests green.
3. **Hosted commands:** implement a small typed Console client and route create/list/status/start/stop/terminate through it. Map common flags to Console's supported options and reject unsupported local-only flags with actionable errors. Add idempotency persistence for uncertain create responses, bounded `--wait`, JSON output, and signal cancellation.
4. **Integration and rollout:** exercise login and all six operations against a disposable Console fixture and database with two organizations; test cross-tenant denial and interrupted requests. Test browser authorization on macOS and Linux. Run a separately authorized real customer-worker lifecycle smoke before declaring hosted provisioning operational. Release the Console API before the CLI, advertise a minimum API version in discovery, and keep the old local config path available as rollback.

## Acceptance criteria

- `login --site` succeeds for production and a specified compatible site, reports the signed-in identity and accessible organizations, and persists no AWS credentials.
- A user can select an organization and verified account, create a desktop, list it, inspect its status, stop, start, and terminate it through Console jobs; IDs and queued versus completed states are unambiguous.
- A second organization cannot read or mutate the desktop, and revoked membership or credentials deny subsequent commands.
- Repeating a create or lifecycle request after a lost response does not create a second desktop/job. `--wait` has a clear timeout and terminal failure exit status.
- An existing `desktopctl --config ...` workflow continues to use its local AWS/Pulumi behavior. Hosted failures cannot trigger local AWS operations.
- Console API, CLI, and docs have contract tests and a version/rollout path; live cloud proof is reported separately from mocked tests.

## Decisions to confirm before implementation

- Whether Console should accept a ZITADEL CLI access token directly or exchange it for a short-lived Console API token after subject mapping. Favor direct validation if it supports immediate membership checks and scoped API audience.
- Whether `context use` should enable hosted mode by default as proposed, or `--site` should be required on every command. Existing scripts without `--config` need explicit migration guidance either way.
- Which existing Console advanced create options should ship in the first CLI slice. Begin with name, account, region, size, profile, and repository; use the same validated options schema for later additions.
