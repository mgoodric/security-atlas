#!/usr/bin/env bash
#
# Self-test for scripts/release-latest.sh and the job order in release.yml. A
# stub `gh` on PATH keeps releases in a file, so the steps run in order against
# the state the one before left.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/scripts/release-latest.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# state: releases.json is [{tag_name,draft,prerelease,assets}], latest is a tag.
# Making the latest release a prerelease leaves `latest` alone when
# FIX_LATEST_STICKS is set, and otherwise moves it to the newest full release.
cat >"$TMP/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
db="$FIX_DIR/releases.json"
args="$*" jqf=""
argv=("$@")
for ((i = 0; i < ${#argv[@]}; i++)); do
  [[ "${argv[i]}" != "--jq" ]] || jqf="${argv[i + 1]}"
done
echo "$args" >>"$FIX_DIR/calls"
[[ -z "${FIX_DOWN:-}" ]] || [[ "$args" != *"$FIX_DOWN"* ]] || { echo "stub gh: HTTP 502" >&2; exit 1; }
case "$args" in
  "release edit "*)
    tag="$3" pre="" latest=""
    for a in "${argv[@]}"; do
      case "$a" in
        --prerelease) pre=true ;;
        --prerelease=false) pre=false ;;
        --latest) latest=true ;;
      esac
    done
    if [[ -n "$pre" ]]; then
      jq --arg t "$tag" --argjson p "$pre" 'map(if .tag_name == $t then .prerelease = $p else . end)' "$db" >"$db.new"
      mv "$db.new" "$db"
    fi
    [[ -z "$latest" ]] || echo "$tag" >"$FIX_DIR/latest"
    if [[ "$pre" == true && -z "${FIX_LATEST_STICKS:-}" && "$(cat "$FIX_DIR/latest")" == "$tag" ]]; then
      jq -r '[.[] | select(.prerelease | not)][0].tag_name // ""' "$db" >"$FIX_DIR/latest"
    fi
    ;;
  *"/releases?per_page=100"*) jq -r "$jqf" "$db" ;;
  *"/releases/latest"*) cat "$FIX_DIR/latest" ;;
  "workflow run container-publish.yml --repo o/r --ref v1.3.0")
    echo start >>"$FIX_DIR/started"
    ;;
  *"/workflows/container-publish.yml/runs?head_sha=tagsha&event=workflow_dispatch"*)
    # FIX_DIR/answer.<n> answers the n-th listing; the last one repeats.
    n=$(($(cat "$FIX_DIR/n" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$FIX_DIR/n"
    while ((n > 0)) && [[ ! -f "$FIX_DIR/answer.$n" ]]; do n=$((n - 1)); done
    if ((n)); then jq -r "$jqf" "$FIX_DIR/answer.$n"; fi
    ;;
  *) echo "stub gh: unexpected: $args" >&2; exit 1 ;;
esac
STUB
chmod +x "$TMP/gh"

fails=0
bad() {
  echo "FAIL: $1" >&2
  [[ ! -f "$TMP/out" ]] || cat "$TMP/out" >&2
  fails=$((fails + 1))
}
rel() { # <tag> <prerelease> [signed]
  local assets='[]'
  [[ -z "${3:-}" ]] || assets="[{\"name\":\"security-atlas_${1#v}_checksums.txt.sigstore.json\"}]"
  echo "{\"tag_name\":\"$1\",\"draft\":false,\"prerelease\":$2,\"assets\":$assets}"
}
given() { # <latest> <release> ...
  rm -rf "$TMP/fix" "$TMP/out"
  mkdir "$TMP/fix"
  echo "$1" >"$TMP/fix/latest"
  shift
  printf '%s\n' "$@" | jq -s . >"$TMP/fix/releases.json"
}
step() { # <expected exit> <label> <step> [tag]
  local rc=0
  : >"$TMP/fix/output"
  : >"$TMP/fix/calls"
  FIX_DIR="$TMP/fix" PATH="$TMP:$PATH" REPO=o/r TAG="${4:-v1.3.0}" GITHUB_SHA=tagsha GITHUB_RUN_ID=42 \
    GITHUB_OUTPUT="$TMP/fix/output" GITHUB_STEP_SUMMARY="" POLL_SECONDS=0 \
    bash "$SCRIPT" "$3" >"$TMP/out" 2>&1 || rc=$?
  [[ "$rc" == "$1" ]] || bad "$2: exit $rc, want $1"
}
latest_is() {
  [[ "$(cat "$TMP/fix/latest")" == "$1" ]] || bad "$2: latest is $(cat "$TMP/fix/latest"), want $1"
}
pre_is() { # <tag> <true|false> <label>
  [[ "$(jq -r --arg t "$1" '.[] | select(.tag_name == $t) | .prerelease' "$TMP/fix/releases.json")" == "$2" ]] ||
    bad "$3: $1 prerelease is not $2"
}
done_is() {
  grep -qx "done=$1" "$TMP/fix/output" || bad "$2: output is not done=$1"
}
says() {
  grep -qF -- "$1" "$TMP/out" || bad "output lacks: $1"
}
no_edit() {
  ! grep -q '^release edit' "$TMP/fix/calls" || bad "$1: a release was edited"
}
new=$(rel v1.3.0 false)
old=$(rel v1.2.0 false signed)

# --- hold, then promote ---
given v1.3.0 "$new" "$old"
step 0 "hold a new release" hold
pre_is v1.3.0 true "hold"
latest_is v1.2.0 "hold"
done_is false "hold"
step 0 "hold again" hold
latest_is v1.2.0 "hold again"
done_is false "hold again"
step 0 "promote" promote
pre_is v1.3.0 false "promote"
latest_is v1.3.0 "promote"
step 0 "promote again" promote
latest_is v1.3.0 "promote again"

# GitHub keeps reading the held release as latest: it is moved by hand.
given v1.3.0 "$new" "$(rel v1.1.0 false signed)" "$old"
FIX_LATEST_STICKS=1 step 0 "latest does not move by itself" hold
latest_is v1.2.0 "latest does not move by itself"

given v1.2.0 "$old"
step 0 "no release yet" hold
done_is false "no release yet"
no_edit "no release yet"

# "Re-run all jobs" after success.
given v1.3.0 "$(rel v1.3.0 false signed)" "$old"
step 0 "hold a finished release" hold
done_is true "hold a finished release"
no_edit "hold a finished release"
latest_is v1.3.0 "hold a finished release"

# Publishing failed half way: files are there, the release is still held.
given v1.2.0 "$(rel v1.3.0 true signed)" "$old"
step 0 "hold after a half-finished publish" hold
done_is false "hold after a half-finished publish"
latest_is v1.2.0 "hold after a half-finished publish"

given v1.3.0 "$new" "$old"
FIX_DOWN="release edit" step 1 "hold cannot edit" hold
says "gh release edit <previous tag> --latest --repo o/r"
grep -q '^done=' "$TMP/fix/output" && bad "a failed hold wrote an output"

given v1.3.0 "$new" "$old"
FIX_DOWN="releases/latest" step 1 "cannot read which release is latest" hold
grep -q '^done=' "$TMP/fix/output" && bad "hold went on without knowing latest"

given v1.3.0 "$new"
FIX_LATEST_STICKS=1 step 1 "no earlier release to fall back to" hold
says "no earlier release"

given v1.2.0 "$(rel v1.3.0 true signed)" "$old"
FIX_DOWN="release edit" step 1 "promote cannot edit" promote
latest_is v1.2.0 "promote cannot edit"
pre_is v1.3.0 true "promote cannot edit"
says "gh run rerun 42 --repo o/r --failed"

given v1.2.0 "$(rel v1.3.0-rc1 true signed)" "$old"
step 0 "suffixed version" promote v1.3.0-rc1
no_edit "suffixed version"
latest_is v1.2.0 "suffixed version"

given v1.4.0 "$(rel v1.4.0 false signed)" "$(rel v1.3.0 true signed)" "$old"
step 0 "an older version finishing late" promote
pre_is v1.3.0 false "an older version finishing late"
latest_is v1.4.0 "an older version finishing late"

# --- images ---
runs() { # <answer number> "<id> <conclusion|running> [branch]" ...
  local n="$1" json="" r id c b st concl
  shift
  for r in "$@"; do
    read -r id c b <<<"$r"
    st=completed concl="\"$c\""
    [[ "$c" != running ]] || { st=in_progress concl=null; }
    json+="{\"id\":$id,\"status\":\"$st\",\"conclusion\":$concl,\"head_branch\":\"${b:-v1.3.0}\"},"
  done
  echo "{\"workflow_runs\":[${json%,}]}" >"$TMP/fix/answer.$n"
}
starts() {
  local n=0
  [[ ! -f "$TMP/fix/started" ]] || n=$(wc -l <"$TMP/fix/started")
  ((n == $1)) || bad "$2: $n image runs started, want $1"
}
images_given() { given v1.2.0 "$(rel v1.3.0 true)" "$old"; }

images_given
runs 2 "7 running"
runs 3 "7 success"
step 0 "start, wait, green" images
starts 1 "start, wait, green"

images_given
runs 1 "5 success main" "6 failure"
runs 3 "5 success main" "6 failure" "7 success"
step 0 "a second attempt after a red image run" images
starts 1 "a second attempt after a red image run"
says "actions/runs/7"

images_given
runs 1 "7 success"
step 0 "images already published" images
starts 0 "images already published"

images_given
runs 1 "7 running"
runs 2 "7 success"
step 0 "reuse the run that is going" images
starts 0 "reuse the run that is going"

images_given
runs 2 "7 failure"
step 1 "image run red" images
says "gh run rerun 42 --repo o/r --failed"

images_given
runs 1 "6 failure"
WAIT_SECONDS=0 step 1 "only the earlier red run is listed" images
says "No green image run"

images_given
WAIT_SECONDS=0 step 1 "the run never appears" images

images_given
FIX_DOWN="workflow run" step 1 "cannot start the image run" images

images_given
FIX_DOWN="container-publish.yml/runs" step 1 "cannot list image runs" images
starts 0 "cannot list image runs"

# --- what release.yml and .goreleaser.yaml must keep ---
job() { # <job name>: that job's block
  awk -v j="  $1:" '$0 == j { on = 1; next } on && /^  [a-z]/ { exit } on' "$ROOT/.github/workflows/release.yml"
}
has() { # <job> <fixed line>
  grep -qF -- "$2" <<<"$(job "$1")" || bad "release.yml job $1 lacks: $2"
}
has full-run "needs: hold"
has full-run "if: needs.hold.outputs.done != 'true'"
has container-images "needs: full-run"
has goreleaser "needs: full-run"
has publish-latest "needs: [goreleaser, container-images]"
has publish-latest "bash scripts/release-latest.sh promote"
! grep -q '^    if:' <<<"$(job publish-latest)" || bad "publish-latest must not override success()"
grep -qx '  prerelease: "true"' "$ROOT/.goreleaser.yaml" ||
  bad ".goreleaser.yaml: GoReleaser would clear the prerelease mark"

if ((fails)); then
  echo "release-latest_test: $fails failure(s)" >&2
  exit 1
fi
echo "release-latest_test: all cases pass"
