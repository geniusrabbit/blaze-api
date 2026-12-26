#!/usr/bin/env bash
# Runs govulncheck and fails on every vulnerability the code calls, except
# the reviewed ones below. An accepted one fails again once a fix is released.
# Extra arguments go to govulncheck, e.g. -db file:///path/to/db
set -euo pipefail

# "<id> <module>", with the reason above each group.
#
# go-jose v3 comes with fosite and has no fixed release (2026-12-26). Its
# parser is reached through client assertions, which
# pkg/auth/oauth2/authserver refuses before fosite sees them: see
# refuseClientAssertion and its tests.
accepted='
GO-2026-6810 github.com/go-jose/go-jose/v3
GO-2026-6812 github.com/go-jose/go-jose/v3
GO-2026-6813 github.com/go-jose/go-jose/v3
'

report=$(mktemp)
trap 'rm -f "$report"' EXIT
# In the JSON format the exit code is non-zero only when the scan itself fails.
go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION:-latest}" \
  -format json "$@" ./... > "$report"

# A finding whose trace starts at a function is one the code calls.
found=$(jq -r 'select(.finding.trace[0].function?) | .finding
  | "\(.osv) \(.trace[0].module) \(.fixed_version // "none")"' "$report" | sort -u)

failed=0
while read -r id module fixed; do
  [[ -n "$id" ]] || continue
  if ! grep -qxF "$id $module" <<< "$accepted"; then
    echo "FAIL     $id $module (fixed in: $fixed) https://pkg.go.dev/vuln/$id"
    failed=1
  elif [[ "$fixed" != none ]]; then
    echo "FAIL     $id $module is accepted, but $fixed fixes it: update and remove it from the list"
    failed=1
  else
    echo "accepted $id $module (no fix released)"
  fi
done <<< "$found"

if [[ "$failed" == 0 ]]; then
  echo "No other vulnerabilities in called code."
fi
exit "$failed"
