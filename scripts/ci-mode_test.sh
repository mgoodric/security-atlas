#!/usr/bin/env bash
#
# Self-test for scripts/ci-mode.sh and .github/full-ci-paths.yml.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/scripts/ci-mode.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fails=0

# check <label> <want "mode go web heavy_code heavy_go heavy_web"> VAR=value...
check() {
  local label="$1" want="$2" got
  shift 2
  : >"$TMP/out"
  env -i PATH="$PATH" GITHUB_OUTPUT="$TMP/out" EVENT_NAME=pull_request ACTION=synchronize \
    PR_AUTHOR=someone HEAD_REF=feature HEAD_REPO=o/r REPO=o/r ALWAYS_FULL=false \
    CODE=true GO=true WEB=false "$@" bash "$SCRIPT" >/dev/null
  got="$(cut -d= -f2 "$TMP/out" | paste -sd' ' -)"
  if [[ "$got" != "$want" ]]; then
    echo "FAIL: $label: got '$got', want '$want'" >&2
    fails=$((fails + 1))
  fi
}

review="review true false false false false"
check "ordinary push" "$review"
check "PR opened" "$review" ACTION=opened
check "push to a PR that already carries full-ci" "$review" HAS_FULL_CI=true
check "label event without full-ci" "$review" ACTION=labeled HAS_FULL_CI=false
check "label event with full-ci" "full true true true true true" ACTION=labeled HAS_FULL_CI=true
check "full-ci label on docs only" "full false false false false false" \
  ACTION=labeled HAS_FULL_CI=true CODE=false GO=false WEB=false
check "label event on a Dependabot PR" "full true true true true true" \
  ACTION=labeled HAS_FULL_CI=false PR_AUTHOR='dependabot[bot]'
check "label event on a release-please PR" "full true true true true true" \
  ACTION=labeled HAS_FULL_CI=false HEAD_REF=release-please--branches--main
check "label event on an always-full PR" "full true true true true true" \
  ACTION=labeled HAS_FULL_CI=false ALWAYS_FULL=true
check "Dependabot" "full true true true true true" PR_AUTHOR='dependabot[bot]'
check "release-please" "full true true true true true" HEAD_REF=release-please--branches--main
check "fork naming its branch like release-please" "$review" \
  HEAD_REF=release-please--branches--main HEAD_REPO=fork/r
check "always-full path" "full true true true true true" ALWAYS_FULL=true
check "path filter gave nothing" "full true true true true true" ALWAYS_FULL=
check "docs only" "full false false false false false" CODE=false GO=false WEB=false
# Outside a pull request the tiers are left as resolved.
check "push to main" "full true false true true false" EVENT_NAME=push ACTION=
check "nightly" "full true true true true true" EVENT_NAME=schedule ACTION= WEB=true

# The path list, matched as paths-filter does for `*` and `**`.
python3 -I - "$ROOT" <<'PY' || fails=$((fails + 1))
import re
import subprocess
import sys

root = sys.argv[1]
globs = []
for line in open(f"{root}/.github/full-ci-paths.yml"):
    line = line.strip()
    if line.startswith("- "):
        globs.append(line[2:].strip().strip('"'))


def rx(glob):
    assert not re.search(r"[?\[\]{}!]", glob), f"unsupported syntax: {glob}"
    out = ""
    for part in re.split(r"(\*\*/|\*\*|\*)", glob):
        out += {"**/": "(?:.*/)?", "**": ".*", "*": "[^/]*"}.get(part, re.escape(part))
    return re.compile(out)


compiled = [(g, rx(g)) for g in globs]
files = subprocess.run(["git", "-C", root, "ls-files"], capture_output=True, text=True, check=True).stdout.split("\n")
bad = [f"pattern matches no file: {g}" for g, r in compiled if not any(r.fullmatch(f) for f in files)]

full = [
    "migrations/sql/x.sql", "internal/db/dbx/models.go", "sqlc.yaml", "internal/tenancy/x.go",
    "internal/auth/localpassword/x.go", "internal/api/register_admin.go", "internal/api/oauth/x.go",
    "internal/authz/x.go", "policies/x.rego", "internal/evidence/ingest/x.go",
    "internal/audit/unifiedlog/x.go", "proto/a/b.proto", "gen/a/b.pb.go", "go.mod", "web/package.json",
    "package-lock.json", "uv.lock", ".github/workflows/ci.yml", "scripts/x.sh",
    "deploy/docker/atlas.Dockerfile", "web/proxy.ts",
]
review = ["internal/risk/x.go", "internal/api/risks/x.go", "web/components/x.tsx", "README.md"]
hit = lambda p: any(r.fullmatch(p) for _, r in compiled)
bad += [f"should run full: {p}" for p in full if not hit(p)]
bad += [f"should not run full: {p}" for p in review if hit(p)]
if not globs:
    bad.append("no patterns read")
for b in bad:
    print(f"FAIL: {b}", file=sys.stderr)
sys.exit(1 if bad else 0)
PY

if ((fails)); then
  echo "ci-mode_test: $fails failure(s)" >&2
  exit 1
fi
echo "ci-mode_test: all cases pass"
