#!/usr/bin/env bash
# Promote one exact, smoke-tested private AMI. Run separately in each region.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: bash scripts/promote-ami.sh --profile PROFILE --account-id ACCOUNT \
  --region REGION --ami AMI_ID --version VERSION \
  --components-state STATE.json --lifecycle-state STATE.json [--apply]

Without --apply, validate and print the promotion plan. The two E2E states
must be passing, cleaned-up runs against the same AMI and release version.
EOF
}

profile='' account_id='' region='' ami_id='' version=''
components_state='' lifecycle_state='' apply=false
while (($#)); do
  case "$1" in
    --profile|--account-id|--region|--ami|--version|--components-state|--lifecycle-state)
      (($# >= 2)) || { usage >&2; exit 2; }
      case "$1" in
        --profile) profile=$2 ;;
        --account-id) account_id=$2 ;;
        --region) region=$2 ;;
        --ami) ami_id=$2 ;;
        --version) version=$2 ;;
        --components-state) components_state=$2 ;;
        --lifecycle-state) lifecycle_state=$2 ;;
      esac
      shift 2 ;;
    --apply) apply=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done

[[ -n "$profile" && "$account_id" =~ ^[0-9]{12}$ && "$region" =~ ^[a-z]{2}-[a-z]+-[0-9]+$ &&
   "$ami_id" =~ ^ami-[0-9a-f]{8,17}$ && "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ &&
   -f "$components_state" && -f "$lifecycle_state" ]] || { usage >&2; exit 2; }
command -v aws >/dev/null && command -v jq >/dev/null || { echo 'aws and jq are required' >&2; exit 2; }

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
release_revision=$(git -C "$repo_root" rev-parse --verify "v${version}^{commit}") || { echo "release tag v$version is unavailable" >&2; exit 1; }
head_revision=$(git -C "$repo_root" rev-parse HEAD)
[[ "$release_revision" == "$head_revision" && "$release_revision" =~ ^[0-9a-f]{40}$ ]] || { echo 'promotion requires the release tag checkout' >&2; exit 1; }
[[ -z "$(git -C "$repo_root" status --porcelain=v1 --untracked-files=all)" ]] || { echo 'promotion requires a clean release checkout' >&2; exit 1; }

actual_account=$(aws sts get-caller-identity --profile "$profile" --query Account --output text)
[[ "$actual_account" == "$account_id" ]] || { echo "AWS account mismatch: expected $account_id, got $actual_account" >&2; exit 1; }

check_state() {
  local path=$1 scenario=$2
  jq -e --arg ami "$ami_id" --arg version "$version" --arg profile "$profile" \
    --arg region "$region" --arg scenario "$scenario" --arg revision "$release_revision" '
    .scenario == $scenario and .test_version == $version and .cli_version == $version and
    .test_revision == $revision and .cli_revision == $revision and
    .release_eligible == true and .ami_id == $ami and
    .profile == $profile and .region == $region and .result == "passed" and
    .desktop_created == true and .desktop_terminated == true and
    .workspace_created == true and .workspace_deleted == true and
    (.run_id | type == "string" and length == 16)
  ' "$path" >/dev/null || { echo "Smoke evidence is incomplete or mismatched: $path" >&2; exit 1; }
}
check_state "$components_state" daily-components
check_state "$lifecycle_state" daily-lifecycle
components_run=$(jq -r .run_id "$components_state")
lifecycle_run=$(jq -r .run_id "$lifecycle_state")
[[ "$components_run" != "$lifecycle_run" ]] || { echo 'Smoke scenarios must use separate fixtures' >&2; exit 1; }

sharing_state=$(aws ec2 get-image-block-public-access-state --profile "$profile" --region "$region" \
  --query ImageBlockPublicAccessState --output text)
[[ "$sharing_state" == unblocked ]] || { echo "AMI public sharing is blocked in $region ($sharing_state); review the regional account setting before promotion" >&2; exit 1; }

image=$(aws ec2 describe-images --profile "$profile" --region "$region" \
  --owners self --image-ids "$ami_id" --output json)
jq -e --arg id "$ami_id" --arg account "$account_id" --arg version "$version" '
  .Images[0] as $image |
  ($image.Tags | map({(.Key): .Value}) | add) as $tags |
  (.Images | length) == 1 and $image.ImageId == $id and $image.OwnerId == $account and
  $image.State == "available" and $image.Public == false and
  ($image.Name | test("^desktopctl-v[0-9]+-[0-9]{8}-[0-9]+$")) and
  $tags.ManagedBy == "desktopctl-packer" and
  $tags.DesktopctlVersion == $version and $tags.DesktopWebVersion == $version and
  $tags.BridgeVersion != null and $tags["ec2:SharedTag/BridgeVersion"] == $tags.BridgeVersion and
  ($tags.ManagedProviderHelperSHA256 | type == "string" and test("^[a-f0-9]{64}$")) and
  $tags["ec2:SharedTag/ManagedProviderHelperSHA256"] == $tags.ManagedProviderHelperSHA256 and
  $tags["ec2:SharedTag/HibernationVerified"] == "false"
' <<< "$image" >/dev/null || { echo 'AMI is not the expected private, available, versioned image' >&2; exit 1; }

echo "Ready to promote $ami_id in account $account_id, region $region (version $version)."
if [[ "$apply" != true ]]; then
  echo 'Dry run only; pass --apply after reviewing the IDs and smoke evidence.'
  exit 0
fi

aws ec2 modify-image-attribute --profile "$profile" --region "$region" \
  --image-id "$ami_id" --launch-permission 'Add=[{Group=all}]'
for attempt in 1 2 3 4 5; do
  public=$(aws ec2 describe-images --profile "$profile" --region "$region" \
    --owners self --image-ids "$ami_id" --query 'Images[0].Public' --output text)
  if [[ "$public" == True || "$public" == true ]]; then
    echo "Published $ami_id and verified Public=true."
    exit 0
  fi
  sleep 2
done
echo "Publication request returned, but Public=true was not observed for $ami_id" >&2
exit 1
