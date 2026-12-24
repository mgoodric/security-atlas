#!/usr/bin/env bash
#
# Accept a failed govulncheck or npm audit run only when every finding in it is
# listed in scan-allowlist.txt. A malformed entry fails either scanner. An
# expired one fails the scanner its ID belongs to (GO- or GHSA-), finding or
# not.
#
#   scan-allowlist.sh govulncheck|npm                  check the list itself
#   scan-allowlist.sh govulncheck report.json          `govulncheck -format json`
#   scan-allowlist.sh npm report.json                  `npm audit --json`
#
# Exit 0: accepted. Anything else: not accepted.
# Tests: go test ./internal/oscal/cosign/

set -euo pipefail

list="${SCAN_ALLOWLIST:-$(dirname "$0")/scan-allowlist.txt}"
today="$(date -u +%F)"

fail() {
  echo "::error::scan allowlist: $*"
  exit 1
}

case "${1-}" in
  govulncheck) own=GO- ;;
  npm) own=GHSA- ;;
  *) fail "unknown scanner '${1-}'" ;;
esac

[[ -r "$list" ]] || fail "cannot read $list"
allowed=" "
while read -r id end reason || [[ -n "$id" ]]; do
  [[ -z "$id" || "$id" == \#* ]] && continue
  [[ -n "$reason" ]] || fail "$id: want an ID, an end date (YYYY-MM-DD) and a reason"
  jq -en --arg d "$end" '$d == ($d | strptime("%Y-%m-%d") | mktime | strftime("%Y-%m-%d"))' >/dev/null 2>&1 ||
    fail "$id: '$end' is not a YYYY-MM-DD date"
  [[ "$id" == GO-* || "$id" == GHSA-* ]] || fail "$id: not a GO- or GHSA- id"
  [[ "$id" == "$own"* ]] || continue
  # The end date is the last day the entry holds.
  [[ ! "$end" < "$today" ]] || fail "$id expired on $end: fix the finding or remove the entry"
  allowed+="$id "
done <"$list"

[[ $# -gt 1 ]] || exit 0

case "$1" in
  govulncheck)
    # Reachable findings are those traced to a function.
    filter='if (.[0].config | type) != "object" then error("not a report") else . end
      | [.[] | .finding // empty | select(.trace[0].function) | .osv]'
    ;;
  npm)
    filter='if length != 1 or (.[0].vulnerabilities | type) != "object" then error("not a report") else . end
      | [.[0].vulnerabilities[].via[] | objects
         | select(.severity == "high" or .severity == "critical") | .url | split("/") | last]'
    ;;
esac

found="$(jq -rs "$filter | unique[]" "$2")" || fail "cannot read the $1 report"
[[ -n "$found" ]] || fail "the $1 report names no finding"
status=0
while read -r id; do
  if [[ "$allowed" == *" $id "* ]]; then
    echo "allowed: $id"
  else
    echo "::error::$1: $id is not in the allowlist"
    status=1
  fi
done <<<"$found"
exit "$status"
