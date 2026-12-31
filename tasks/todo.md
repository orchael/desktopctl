# Task: Customer worker dependency security

## Context
User requested a reviewed Console release candidate for Biokeytic DEV.

## Scope
Update vulnerable dependencies in all three separate Pulumi Go modules. Keep the CLI root module and application behavior unchanged. Add CI compilation/tests for these modules, since root `go test ./...` does not cover nested modules.

## Acceptance Criteria
Patched SSH crypto, Git transport/storage, compression and gRPC versions in the worker source; module test results recorded in the PR.

## Test Strategy
Run each Pulumi module's `go test ./...`, root tests, and CI workflow syntax validation. Dependency updates do not change provisioning contracts.

## Rollback Strategy
Revert the dependency/CI commit and restore the previously pinned Console worker source revision; retain customer state and encryption keys.

## Outcome
Root Go tests and all three nested Pulumi module checks passed locally. The desktop module currently has no test files, so its check compiles the program. CI now checks each module explicitly.


# Task: Verify reused GitHub SSH keys during setup

## Context
A desktop failed to clone private repositories because setup had reused a complete AWS secret without checking whether GitHub still had its SSH public key.

## Scope
Check the stored key pair and GitHub account registration in interactive and noninteractive `desktopctl setup`; register the existing key when missing.

## Acceptance Criteria
- [x] Reused matching keys remain unchanged when already registered.
- [x] A missing key is registered once, without rotating or rewriting the AWS secret.
- [x] Invalid key pairs and insufficient GitHub key permissions stop setup before continuing.

## Test Strategy
Focused command package tests cover registered, missing, forbidden and mismatched keys. The full command package test suite runs locally; root CI will cover the branch after PR creation.

## Rollback Strategy
Revert the setup verification commit; existing AWS secrets and GitHub keys are not removed.

## Outcome
The reused-key path now checks GitHub account keys before setup succeeds. The key registration API call has a bounded timeout.

# Task: Default managed desktop provider settings

## Context
Consolidate the Claude workspace and verified provider review branches into one PR. Remove their create flags and choose compatible defaults from the selected workspace and bridgectl version.

## Scope
Standard desktop creation, CLI flags, bootstrap selection, and operator documentation. Keep the safety checks in the existing provisioning helper.

## Acceptance Criteria
- [x] The four provider create flags are absent.
- [x] Fresh local 1.14.2 managed desktops get Claude trust and Codex edits.
- [x] Verified Codex and exact Claude review default on only with managed 1.14.3 or newer images.
- [x] EFS, older images, and execution hosts retain their current workspace policy.

## Test Strategy
The default matrix and removed flags have focused Go tests. `go test ./...` passes locally. The PR runs CI; new desktop validation requires an image built from this branch.

## Rollback Strategy
Revert the consolidated PR before release, or select an earlier known-good AMI for new desktops. Existing desktops are not changed by the CLI branch alone.

## Outcome
The compatibility matrix now defaults remote review on managed 1.14.3 images. The version pin is updated and the latest main changes are merged. Live desktop validation is scheduled after the consolidated PR and a private branch AMI are available.
