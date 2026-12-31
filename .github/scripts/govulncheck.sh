#!/usr/bin/env bash
set -euo pipefail

# Scans this module with govulncheck and fails when the code calls a function
# with a known vulnerability. Advisories in imported or required modules whose
# vulnerable functions are never called are listed but do not fail the scan.
#
# An advisory in ACCEPTED is tolerated only while it has no fixed version. As
# soon as a fix is published the scan fails, so the exception cannot outlive
# its reason.
#
# Inputs (env):
#   GOVULNCHECK - optional scanner command (used by govulncheck.test.sh);
#                 defaults to the pinned version below.

GOVULNCHECK_VERSION="v1.11.0"

# <advisory> <why it is accepted>
ACCEPTED="
GO-2024-3218 content censorship in the DHT: no fixed version exists, and internal/p2p/libp2p turns DHT content routing off (DisableProviders, DisableValues).
"

report="$(mktemp)"
trap 'rm -f "$report"' EXIT

# With -format json, govulncheck exits 0 even when it finds something, so a
# non-zero status here always means that the scan itself failed.
if [ -n "${GOVULNCHECK:-}" ]; then
  "$GOVULNCHECK" -format json ./... > "$report"
else
  go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}" -format json ./... > "$report"
fi

# Only a symbol-level report says which functions are called. Any other report
# would always pass, so refuse it.
if ! jq -es 'any(.[]; .config.scan_level == "symbol")' "$report" > /dev/null; then
  echo "govulncheck did not produce a symbol-level report" >&2
  exit 1
fi

jq -rs '.[] | select(.config) | .config |
  "Scanned with \(.scanner_name) \(.scanner_version), \(.go_version), advisories of \(.db_last_modified)"' "$report"

# One line per advisory: <id> <called|not-called> <fixed version or -> <module>@<version> <summary>
findings="$(jq -rs '
  (map(select(.osv) | {key: .osv.id, value: .osv.summary}) | from_entries) as $summary
  | map(select(.finding) | .finding)
  | group_by(.osv)[]
  | .[0].osv as $id
  | (if any(.[]; .trace[0].function != null) then "called" else "not-called" end) as $reach
  | ([.[].fixed_version | select(. != null and . != "")][0] // "-") as $fixed
  | "\($id) \($reach) \($fixed) \(.[0].trace[0].module)@\(.[0].trace[0].version // "-") \($summary[$id] // "")"
' "$report")"

failed=0
while read -r id reach fixed module summary; do
  [ -n "$id" ] || continue
  if [ "$reach" != "called" ]; then
    echo "info - $id ($module, fixed in $fixed) is not called: $summary"
  elif reason="$(grep -m1 "^${id} " <<<"$ACCEPTED")"; then
    if [ "$fixed" = "-" ]; then
      echo "accepted - $id ($module): ${reason#* }"
    else
      echo "FAIL - $id ($module) is now fixed in $fixed: update it and remove the exception"
      failed=1
    fi
  else
    echo "FAIL - $id ($module, fixed in $fixed): $summary"
    echo "       https://pkg.go.dev/vuln/$id"
    failed=1
  fi
done <<<"$findings"

if [ "$failed" -ne 0 ]; then
  echo "This code calls functions with known vulnerabilities." >&2
  exit 1
fi
echo "No vulnerability that needs action."
