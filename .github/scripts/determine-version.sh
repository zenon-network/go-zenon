#!/usr/bin/env bash
set -euo pipefail

# Computes the go-zenon-v1 znnd/libznn release version from the current git checkout.
# Mirrors zenon-rs / go-zenon's .github/scripts/determine-version.sh while supporting
# checkouts without a v* git tag (falling back to an optional VERSION file or
# v0.1.0) and classifying v0.* / beta / rc / dev / testnet builds as pre-releases.
#
# Inputs (env):
#   REF_TYPE         - "tag" or "branch" (mirrors github.ref_type)
#   REF_NAME         - tag name or branch name (mirrors github.ref_name)
#   PUBLISH_OVERRIDE - optional "true" / "false" (e.g. from workflow_dispatch)
#
# Outputs: printed to stdout as key=value lines, and appended to $GITHUB_OUTPUT
# when that variable is set.

read_base_version() {
  if [ -f "VERSION" ]; then
    local v
    v="$(tr -d '[:space:]' < VERSION)"
    if [ -n "$v" ]; then
      case "$v" in
        v*) printf '%s' "$v" ;;
        *)  printf 'v%s' "$v" ;;
      esac
      return 0
    fi
  fi
  printf 'v0.1.0'
}

if [ "${REF_TYPE}" = "tag" ]; then
  VERSION="${REF_NAME}"
  PUBLISH="true"
  case "${REF_NAME}" in
    v0.* | *-alpha* | *-beta* | *-rc* | *-dev | *-dev-* | *-dev.* | *-testnet | *-testnet-* | *-testnet.*)
      PRERELEASE="true"
      ;;
    *)
      PRERELEASE="false"
      ;;
  esac
else
  BASE_TAG="$(git describe --tags --abbrev=0 --match 'v[0-9]*' \
    --exclude '*-dev' --exclude '*-dev-*' --exclude '*-dev.*' \
    --exclude '*-testnet' --exclude '*-testnet-*' --exclude '*-testnet.*' \
    --exclude '*-beta-*' 2>/dev/null || true)"
  if [ -n "$BASE_TAG" ]; then
    BASE_VERSION="${BASE_TAG%-alphanet}"
    COUNT="$(git rev-list "${BASE_TAG}..HEAD" --count)"
  else
    BASE_VERSION="$(read_base_version)"
    COUNT="$(git rev-list HEAD --count)"
  fi
  HASH="$(git rev-parse --short HEAD)"

  case "${REF_NAME}" in
    main)
      VERSION="${BASE_VERSION}-beta-${COUNT}-g${HASH}"
      PRERELEASE="true"
      PUBLISH="true"
      ;;
    dev | develop)
      VERSION="${BASE_VERSION}-dev-${COUNT}-g${HASH}"
      PRERELEASE="true"
      PUBLISH="true"
      ;;
    testnet)
      VERSION="${BASE_VERSION}-testnet-${COUNT}-g${HASH}"
      PRERELEASE="true"
      PUBLISH="true"
      ;;
    *)
      VERSION="${BASE_VERSION}-beta-${COUNT}-g${HASH}"
      PRERELEASE="true"
      # Non-channel branches build downloadable test artifacts without minting
      # a release tag unless explicitly overridden.
      PUBLISH="false"
      ;;
  esac
fi

if [ -n "${PUBLISH_OVERRIDE:-}" ]; then
  case "${PUBLISH_OVERRIDE}" in
    true | false) PUBLISH="${PUBLISH_OVERRIDE}" ;;
    *)
      echo "PUBLISH_OVERRIDE must be 'true' or 'false' (got '${PUBLISH_OVERRIDE}')" >&2
      exit 1
      ;;
  esac
fi

# Label for pre-releases: "Release Candidate" for a vX.Y.Z-rcN tag, otherwise
# "Pre-release". Stable releases have none.
STAGE=""
if [ "${PRERELEASE}" = "true" ]; then
  STAGE="Pre-release"
  if [ "${REF_TYPE}" = "tag" ] && [[ "${VERSION}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-rc\.?[0-9]+$ ]]; then
    STAGE="Release Candidate"
  fi
fi
RELEASE_NAME="${VERSION}${STAGE:+ (${STAGE})}"

OUTPUT="version=$VERSION
release_name=$RELEASE_NAME
release_tag=$VERSION
prerelease=$PRERELEASE
stage=$STAGE
publish=$PUBLISH"

echo "$OUTPUT"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "$OUTPUT" >> "$GITHUB_OUTPUT"
fi
