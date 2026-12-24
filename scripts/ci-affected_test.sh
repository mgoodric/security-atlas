#!/usr/bin/env bash
#
# Self-test for scripts/ci-affected.py, on a made-up package graph.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/scripts/ci-affected.py"
TMP="$(mktemp -d)"
TMP="$(cd "$TMP" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
fails=0

# leaf <- mid <- api; other stands alone; helper's users import it from tests;
# db holds the tests that read repo files; emb embeds a yaml.
pkg() {
  printf '{"ImportPath":"m/%s","Dir":"%s/%s","Imports":%s,"TestImports":%s,"EmbedFiles":%s,"TestGoFiles":%s}\n' \
    "$1" "$TMP" "$1" "${2:-[]}" "${3:-[]}" "${4:-[]}" "${5:-[\"a_test.go\"]}"
}
{
  pkg internal/leaf
  pkg internal/mid '["m/internal/leaf"]'
  pkg internal/api '["m/internal/mid"]'
  pkg internal/other
  pkg internal/helper
  pkg internal/usesleaf '[]' '["m/internal/leaf","m/internal/helper"]'
  pkg internal/db
  pkg internal/db/sub
  pkg internal/emb '[]' '[]' '["data/x.yaml"]'
  pkg data '[]' '[]' '["y.yaml"]'
  pkg internal/core
  pkg internal/u1 '["m/internal/core"]'
  pkg internal/u2 '["m/internal/core"]'
  pkg internal/u3 '["m/internal/core"]'
  pkg internal/u4 '["m/internal/core"]'
  pkg internal/u5 '["m/internal/core"]'
  pkg internal/u6 '["m/internal/core"]'
  pkg internal/u7 '["m/internal/core"]'
  pkg internal/u8 '["m/internal/core"]'
  pkg internal/notier
} >"$TMP/golist"
cat >"$TMP/manifest" <<'EOF'
# comment
A ./internal/db/...
A ./internal/leaf
A ./internal/mid
B1 ./internal/api/...
B1 ./internal/other
B1 ./internal/usesleaf
B1 ./internal/emb
B2 ./internal/u2
B2 ./internal/u1
EOF

# check <label> <leg> <want, space separated> <changed json>
check() {
  local label="$1" got
  got="$(CHANGED="$4" python3 -I "$SCRIPT" --leg "$2" --manifest "$TMP/manifest" \
    --go-list "$TMP/golist" --root "$TMP" 2>/dev/null | paste -sd' ' -)"
  if [[ "$got" != "$3" ]]; then
    echo "FAIL: $label: got '$got', want '$3'" >&2
    fails=$((fails + 1))
  fi
}

all_a="./internal/db/... ./internal/leaf ./internal/mid"
all_b="./internal/api/... ./internal/other ./internal/usesleaf ./internal/emb"

check "reverse dependencies" A "./internal/leaf ./internal/mid" '["internal/leaf/l.go"]'
check "importers and test importers" B1 "./internal/api ./internal/usesleaf" '["internal/leaf/l.go"]'
check "a test file stays in its package" A "./internal/leaf" '["internal/leaf/l_test.go"]'
check "a test file selects nothing elsewhere" B1 "" '["internal/leaf/l_test.go"]'
check "a helper only tests import" B1 "./internal/usesleaf" '["internal/helper/h.go"]'
check "an unrelated package" B1 "./internal/other" '["internal/other/o.go"]'
check "nothing affected in the leg" A "" '["internal/other/o.go"]'
check "an embedded file" B1 "./internal/emb" '["internal/emb/data/x.yaml"]'
check "an embedded file outside internal/" A "$all_a" '["data/y.yaml"]'
check "a shared package" A "$all_a" '["internal/core/c.go"]'
check "code that no integration package covers" A "$all_a" '["internal/notier/n.go"]'
check "manifest order, not alphabetical" B2 "./internal/u2 ./internal/u1" '["internal/u2/x.go","internal/u1/x.go"]'
check "a file a test reads" A "./internal/db" '["web/lib/contracts/check-enums.golden.json"]'
check "notes nothing reads" B1 "" '["changelog.d/1.fixed.md","docs/audit-log/x.md","README.md","docs-site/docs/x.md","docs/openapi.yaml","web/app/page.tsx"]'
check "another contract golden" B1 "$all_b" '["web/lib/contracts/other.golden.json"]'
check "testdata" B1 "$all_b" '["internal/leaf/testdata/x.json"]'
check "a deleted package" A "$all_a" '["internal/gone/g.go"]'
check "a file it cannot place" A "$all_a" '["internal/leaf/l.go","Makefile"]'
check "a doc beside code" A "" '["internal/leaf/NOTES.md"]'
check "another doc under docs" A "$all_a" '["docs/lifecycles/x.yaml"]'
check "empty list" A "$all_a" '[]'
check "not JSON" A "$all_a" ''

# Every entry of the real manifest must be matched by in_leg's two forms.
if grep -vE '^[[:space:]]*(#|$)' "$ROOT/scripts/integration-shards.txt" |
  awk '{print $2}' | grep -vE '^\./[A-Za-z0-9_./-]+$' >&2; then
  echo "FAIL: a manifest entry the selector does not understand" >&2
  fails=$((fails + 1))
fi

if ((fails)); then
  echo "ci-affected_test: $fails failure(s)" >&2
  exit 1
fi
echo "ci-affected_test: all cases pass"
