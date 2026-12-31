#!/usr/bin/env bash
set -euo pipefail

# Regression tests for determine-version.sh's base-tag, VERSION fallback,
# channel suffix, prerelease classification, and release label.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DETERMINE_VERSION="${SCRIPT_DIR}/determine-version.sh"

pass=0
fail=0

assert_eq() {
  local desc="$1" expected="$2" actual="$3"
  if [ "$expected" = "$actual" ]; then
    echo "ok - $desc"
    pass=$((pass + 1))
  else
    echo "FAIL - $desc: expected '$expected', got '$actual'"
    fail=$((fail + 1))
  fi
}

assert_matches() {
  local desc="$1" pattern="$2" actual="$3"
  if [[ "$actual" =~ $pattern ]]; then
    echo "ok - $desc ($actual)"
    pass=$((pass + 1))
  else
    echo "FAIL - $desc: '$actual' does not match /$pattern/"
    fail=$((fail + 1))
  fi
}

count_occurrences() {
  local haystack="$1" needle="$2"
  grep -o -- "$needle" <<<"$haystack" | wc -l | tr -d ' '
}

new_repo() {
  WORK="$(mktemp -d)"
  git -C "$WORK" init -q
  git -C "$WORK" config user.email test@example.com
  git -C "$WORK" config user.name test
  git -C "$WORK" config commit.gpgSign false
  git -C "$WORK" config tag.gpgSign false
  git -C "$WORK" config tag.forceSignAnnotated false
  printf '0.1.0\n' > "$WORK/VERSION"
}

commit() {
  git -C "$WORK" commit --allow-empty -q -m "$1"
}

tag() {
  git -C "$WORK" tag "$1"
}

count_since() {
  git -C "$WORK" rev-list "$1..HEAD" --count
}

run_determine_version() {
  local ref_type="$1" ref_name="$2" publish_override="${3:-}"
  local out
  out="$(cd "$WORK" && REF_TYPE="$ref_type" REF_NAME="$ref_name" PUBLISH_OVERRIDE="$publish_override" "$DETERMINE_VERSION")"
  OUT_VERSION="$(sed -n 's/^version=//p' <<<"$out")"
  OUT_RELEASE_NAME="$(sed -n 's/^release_name=//p' <<<"$out")"
  OUT_PRERELEASE="$(sed -n 's/^prerelease=//p' <<<"$out")"
  OUT_STAGE="$(sed -n 's/^stage=//p' <<<"$out")"
  OUT_PUBLISH="$(sed -n 's/^publish=//p' <<<"$out")"
}

echo "== Case 1: untagged repo falls back to VERSION/v0.1.0 as a pre-release =="
new_repo
commit "c1"
commit "c2"
run_determine_version branch main
assert_matches "untagged main version" "^v0\.1\.0-beta-2-g[0-9a-f]+\$" "$OUT_VERSION"
assert_eq "untagged main release name" "$OUT_VERSION (Pre-release)" "$OUT_RELEASE_NAME"
assert_eq "untagged main prerelease" "true" "$OUT_PRERELEASE"
assert_eq "untagged main publish" "true" "$OUT_PUBLISH"
tag "$OUT_VERSION"
commit "c3"
run_determine_version branch main
assert_matches "second untagged main build does not double-suffix -beta-" "^v0\.1\.0-beta-3-g[0-9a-f]+\$" "$OUT_VERSION"
assert_eq "single -beta- suffix" "1" "$(count_occurrences "$OUT_VERSION" '\-beta\-')"

echo "== Case 2: two consecutive dev releases after a base tag =="
new_repo
commit "base"
tag "v0.1.0-beta.1"
commit "c1"
count1="$(count_since v0.1.0-beta.1)"
run_determine_version branch dev
assert_matches "first dev build version" "^v0\.1\.0-beta\.1-dev-${count1}-g[0-9a-f]+\$" "$OUT_VERSION"
assert_eq "first dev prerelease" "true" "$OUT_PRERELEASE"
tag "$OUT_VERSION"
commit "c2"
count2="$(count_since v0.1.0-beta.1)"
run_determine_version branch dev
assert_matches "second dev build version" "^v0\.1\.0-beta\.1-dev-${count2}-g[0-9a-f]+\$" "$OUT_VERSION"
assert_eq "single -dev- suffix" "1" "$(count_occurrences "$OUT_VERSION" '\-dev\-')"

echo "== Case 3: testnet and dev prerelease families do not cross-contaminate =="
new_repo
commit "base"
tag "v0.2.0"
commit "d1"
run_determine_version branch dev
tag "$OUT_VERSION"
commit "t1"
count_t="$(count_since v0.2.0)"
run_determine_version branch testnet
assert_matches "testnet bases off v0.2.0" "^v0\.2\.0-testnet-${count_t}-g[0-9a-f]+\$" "$OUT_VERSION"
assert_eq "testnet publish" "true" "$OUT_PUBLISH"
tag "$OUT_VERSION"
commit "d2"
count_d="$(count_since v0.2.0)"
run_determine_version branch develop
assert_matches "develop bases off v0.2.0" "^v0\.2\.0-dev-${count_d}-g[0-9a-f]+\$" "$OUT_VERSION"
tag "v0.2.0-testnet.1"
tag "v0.2.0-dev.1"
commit "m1"
count_m="$(count_since v0.2.0)"
run_determine_version branch main
assert_matches "main ignores dotted dev/testnet tags and bases off v0.2.0" "^v0\.2\.0-beta-${count_m}-g[0-9a-f]+\$" "$OUT_VERSION"

echo "== Case 4: explicit tags classified accurately (v0.* & beta/rc are prerelease; v1.0.0 is stable) =="
new_repo
commit "base"
for t in v0.1.0 v0.1.0-beta.1 v1.0.0-rc1 v1.0.0-dev v1.0.0-dev.1 v1.0.0-testnet v1.0.0-testnet.1 v1.0.0-dev-5-gabc1234 v1.0.0-testnet-5-gabc1234; do
  run_determine_version tag "$t"
  assert_eq "$t prerelease" "true" "$OUT_PRERELEASE"
  assert_eq "$t publish" "true" "$OUT_PUBLISH"
done
run_determine_version tag "v1.0.0"
assert_eq "v1.0.0 prerelease" "false" "$OUT_PRERELEASE"
assert_eq "v1.0.0 release name verbatim" "v1.0.0" "$OUT_RELEASE_NAME"
assert_eq "v1.0.0 has no stage" "" "$OUT_STAGE"
for t in v1.0.0-rc1 v1.0.0-rc.2 v1.2.3-rc10; do
  run_determine_version tag "$t"
  assert_eq "$t release name" "$t (Release Candidate)" "$OUT_RELEASE_NAME"
  assert_eq "$t stage" "Release Candidate" "$OUT_STAGE"
done
for t in v0.1.0 v1.0.0-dev v1.0.0-rc1-beta-3-gabc1234; do
  run_determine_version tag "$t"
  assert_eq "$t release name" "$t (Pre-release)" "$OUT_RELEASE_NAME"
  assert_eq "$t stage" "Pre-release" "$OUT_STAGE"
done

echo "== Case 5: feature branch dispatch builds without publishing unless overridden =="
new_repo
commit "base"
run_determine_version branch feat/my-test
assert_eq "feature branch default publish" "false" "$OUT_PUBLISH"
assert_eq "feature branch prerelease" "true" "$OUT_PRERELEASE"
run_determine_version branch main "false"
assert_eq "explicit publish=false override respected" "false" "$OUT_PUBLISH"

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
