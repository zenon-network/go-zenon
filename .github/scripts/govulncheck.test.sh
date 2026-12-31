#!/usr/bin/env bash
set -euo pipefail

# Regression tests for govulncheck.sh: which advisories fail the scan, which are
# only listed, and that a broken scan never passes.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCAN="${SCRIPT_DIR}/govulncheck.sh"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Stand-in for the scanner: prints a prepared report and exits with a set status.
cat > "$work/govulncheck" <<'FAKE'
#!/usr/bin/env bash
cat "$FAKE_REPORT"
exit "${FAKE_STATUS:-0}"
FAKE
chmod +x "$work/govulncheck"

pass=0
fail=0

CONFIG='{"config":{"scanner_name":"govulncheck","scanner_version":"v0","go_version":"go0","db_last_modified":"2026-01-01T00:00:00Z","scan_level":"symbol"}}'

# finding <id> <fixed version or ""> <module|package|symbol>
finding() {
  local fixed="" frame='"module":"example.com/m","version":"v1.0.0"'
  if [ -n "$2" ]; then fixed="\"fixed_version\":\"$2\","; fi
  case "$3" in
    package) frame="$frame,\"package\":\"example.com/m/p\"" ;;
    symbol) frame="$frame,\"package\":\"example.com/m/p\",\"function\":\"F\"" ;;
  esac
  echo "{\"osv\":{\"id\":\"$1\",\"summary\":\"summary of $1\"}}"
  echo "{\"finding\":{\"osv\":\"$1\",${fixed}\"trace\":[{$frame}]}}"
}

# check <description> <pass|fail> <text expected in the output> <report> [scanner status]
check() {
  local desc="$1" want="$2" text="$3" report="$4" got="pass" out
  printf '%s\n' "$report" > "$work/report.json"
  out="$(GOVULNCHECK="$work/govulncheck" FAKE_REPORT="$work/report.json" FAKE_STATUS="${5:-0}" \
    bash "$SCAN" 2>&1)" || got="fail"
  if [ "$got" = "$want" ] && grep -qF -- "$text" <<<"$out"; then
    echo "ok - $desc"
    pass=$((pass + 1))
  else
    echo "FAIL - $desc: expected $want with '$text', got $got:"
    sed 's/^/    /' <<<"$out"
    fail=$((fail + 1))
  fi
}

check "no advisory" pass "No vulnerability that needs action." "$CONFIG"
check "called, fix available" fail "FAIL - GO-2000-0001 (example.com/m@v1.0.0, fixed in v1.0.1): summary of GO-2000-0001" \
  "$CONFIG$(finding GO-2000-0001 v1.0.1 symbol)"
check "called, no fix" fail "FAIL - GO-2000-0001" "$CONFIG$(finding GO-2000-0001 "" symbol)"
check "required but not imported" pass "info - GO-2000-0001" "$CONFIG$(finding GO-2000-0001 v1.0.1 module)"
check "imported but not called" pass "info - GO-2000-0001" "$CONFIG$(finding GO-2000-0001 v1.0.1 package)"
check "called is found behind less specific findings" fail "FAIL - GO-2000-0001" \
  "$CONFIG$(finding GO-2000-0001 v1.0.1 module)$(finding GO-2000-0001 v1.0.1 package)$(finding GO-2000-0001 v1.0.1 symbol)"
check "accepted while no fix exists" pass "accepted - GO-2024-3218" "$CONFIG$(finding GO-2024-3218 "" symbol)"
check "accepted ends when a fix exists" fail "remove the exception" "$CONFIG$(finding GO-2024-3218 v9.9.9 symbol)"
check "accepted does not hide another advisory" fail "FAIL - GO-2000-0001" \
  "$CONFIG$(finding GO-2024-3218 "" symbol)$(finding GO-2000-0001 v1.0.1 symbol)"
check "a longer id is not taken for an accepted one" fail "FAIL - GO-2024-32180" "$CONFIG$(finding GO-2024-32180 "" symbol)"
check "scanner fails" fail "" "$CONFIG" 1
check "scanner prints nothing" fail "did not produce a symbol-level report" ""
check "scan is not symbol-level" fail "did not produce a symbol-level report" "${CONFIG/\"symbol\"/\"module\"}"
check "report is cut off" fail "" "$CONFIG{\"finding\":{\"osv\":"

echo "---"
echo "passed: $pass, failed: $fail"
[ "$fail" -eq 0 ]
