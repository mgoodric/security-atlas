#!/usr/bin/env bash
# Self-test for deploy/docker/bootstrap/crosswalks.sh (security-atlas#3125).
#
# SOC2_CROSSWALK selects the crosswalk bootstrap imports for SOC 2: unset =
# the bundled file, <path> = that file instead, none = no import. atlas-cli
# and psql are stubs that record their calls; the `soc2` framework row is
# created only by `catalog import-crosswalk`, so "no import-crosswalk call
# for SOC 2" is "no soc2 row afterward".
#
# Run: bash scripts/crosswalks_test.sh
# Exits non-zero if any case fails.

set -eu

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
HELPER="$ROOT/deploy/docker/bootstrap/crosswalks.sh"
BOOT="$ROOT/deploy/docker/bootstrap/bootstrap.sh"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/cw"
: >"$tmp/cw/soc2-tsc-2017.yaml"
: >"$tmp/cw/hipaa.yaml"
: >"$tmp/own.yaml"

cat >"$tmp/bin/atlas-cli" <<'EOF'
#!/bin/sh
echo "atlas-cli $*" >>"$CALLS"
# one line per call, each argument followed by "|": a path with a space split
# into two words shows up as two fields.
{ printf 'argv:'; printf '%s|' "$@"; echo; } >>"$CALLS.argv"
EOF
# psql stub: the sample-release lookup (#3126) answers $SAMPLE_COUNT (default
# 0, not loaded); every other query answers 0 (no soc2 framework row).
cat >"$tmp/bin/psql" <<'EOF'
#!/bin/sh
case "$*" in
*framework_versions*) [ -z "${PSQL_FAIL:-}" ] || exit 1; echo "${SAMPLE_COUNT:-0}" ;;
*) echo 0 ;;
esac
EOF
chmod +x "$tmp/bin/atlas-cli" "$tmp/bin/psql"

pass=0
fail=0
ok() { pass=$((pass + 1)); }
bad() { fail=$((fail + 1)); echo "FAIL: $1" >&2; }

# run_case NAME SOC2_CROSSWALK-value-or-"-"(unset) -> sets $calls, $out, $rc
run_case() {
    CALLS="$tmp/calls.$1"
    : >"$CALLS"
    : >"$CALLS.argv"
    set +e
    if [ "$2" = "-" ]; then
        out="$(env -u SOC2_CROSSWALK PATH="$tmp/bin:$PATH" CALLS="$CALLS" CROSSWALKS_DIR="$tmp/cw" PSQL_URL=x \
            sh -c 'set -eu; . "$1"; log() { echo "$*"; }; in_container() { return 1; }; import_soc2_crosswalk' _ "$HELPER" 2>&1)"
    else
        out="$(SOC2_CROSSWALK="$2" PATH="$tmp/bin:$PATH" CALLS="$CALLS" CROSSWALKS_DIR="$tmp/cw" PSQL_URL=x \
            sh -c 'set -eu; . "$1"; log() { echo "$*"; }; in_container() { return 1; }; import_soc2_crosswalk' _ "$HELPER" 2>&1)"
    fi
    rc=$?
    set -e
    calls="$(cat "$CALLS")"
}

# default: bundled file imported (unchanged behaviour)
run_case default -
[ "$rc" = 0 ] && [ "$calls" = "atlas-cli catalog import-crosswalk $tmp/cw/soc2-tsc-2017.yaml" ] && ok || bad "default imports bundled file; got rc=$rc calls=$calls"

# empty string behaves as unset
run_case empty ""
[ "$rc" = 0 ] || bad "empty exits 0; got rc=$rc"
[ "$calls" = "atlas-cli catalog import-crosswalk $tmp/cw/soc2-tsc-2017.yaml" ] && ok || bad "empty imports bundled file; got $calls"

# BYO path: that file, not the bundled one
run_case path "$tmp/own.yaml"
[ "$rc" = 0 ] && [ "$calls" = "atlas-cli catalog import-crosswalk $tmp/own.yaml" ] && ok || bad "path imports own file only; got rc=$rc calls=$calls"

# none: no import at all, and the first-install hint still lists the others
run_case none none
[ "$rc" = 0 ] && [ -z "$calls" ] && ok || bad "none imports nothing; got rc=$rc calls=$calls"
case "$out" in *"importing no SOC 2 crosswalk"*) ok ;; *) bad "none logs the skip; got $out" ;; esac
case "$out" in *"import-crosswalk $tmp/cw/hipaa.yaml"*) ok ;; *) bad "none still prints the hint for other crosswalks; got $out" ;; esac
case "$out" in *"soc2-tsc-2017.yaml"*) bad "hint must not list the bundled SOC 2 file; got $out" ;; *) ok ;; esac

# missing BYO file fails closed, imports nothing
run_case missing "$tmp/nope.yaml"
[ "$rc" != 0 ] && [ -z "$calls" ] && ok || bad "missing file must fail with no import; got rc=$rc calls=$calls"

case "$out" in *"'none'"*) ok ;; *) bad "missing-file error names none; got $out" ;; esac

# a path containing a space is passed as one argument
mkdir -p "$tmp/with space"
: >"$tmp/with space/own.yaml"
run_case space "$tmp/with space/own.yaml"
[ "$rc" = 0 ] && [ "$calls" = "atlas-cli catalog import-crosswalk $tmp/with space/own.yaml" ] && ok || bad "space path imported intact; got rc=$rc calls=$calls"
[ "$(cat "$CALLS.argv")" = "argv:catalog|import-crosswalk|$tmp/with space/own.yaml|" ] && ok || bad "space path is one argument; got $(cat "$CALLS.argv")"

# a directory is "not a regular file", not "not found"
run_case dir "$tmp/cw"
[ "$rc" != 0 ] && [ -z "$calls" ] && ok || bad "directory must fail with no import; got rc=$rc calls=$calls"
case "$out" in *"not a regular file"*) ok ;; *) bad "directory error says not a regular file; got $out" ;; esac

# an unreadable file gets its own message (skipped when running as root)
if [ "$(id -u)" != 0 ]; then
    : >"$tmp/unreadable.yaml"
    chmod 000 "$tmp/unreadable.yaml"
    run_case unreadable "$tmp/unreadable.yaml"
    [ "$rc" != 0 ] && [ -z "$calls" ] && ok || bad "unreadable file must fail with no import; got rc=$rc calls=$calls"
    case "$out" in *"not readable"*) ok ;; *) bad "unreadable error says not readable; got $out" ;; esac
fi

# sample_release_needed (#3126): the sample loads only when stock controls or
# the bundled SOC 2 crosswalk pin to it.
mkdir -p "$tmp/ctl/a" "$tmp/noctl"
: >"$tmp/ctl/a/control.yaml"
printf '{\n  "release_version": "test-2026.3",\n  "x": 1\n}\n' >"$tmp/sample.json"
printf 'scf_release: "test-2026.3"  # sample\n' >"$tmp/pins-sample.yaml"
printf 'scf_release: "2025.4"\n' >"$tmp/pins-byo.yaml"
sample_needed() { # CONTROLS_DIR SOC2_CROSSWALK -> rc, $out
    set +e
    out="$(SOC2_CROSSWALK="$2" CONTROLS_DIR="$1" SCF_SAMPLE="$tmp/sample.json" sh -c 'set -eu; . "$1"; sample_release_needed' _ "$HELPER" 2>&1)"
    rc=$?
    set -e
}
sample_needed "$tmp/ctl" none
[ "$rc" = 0 ] && ok || bad "stock controls load the sample even with SOC2_CROSSWALK=none; rc=$rc"
sample_needed "$tmp/noctl" ""
[ "$rc" = 0 ] && ok || bad "bundled crosswalk loads the sample with empty CONTROLS_DIR; rc=$rc"
sample_needed "$tmp/noctl" none
[ "$rc" != 0 ] && [ -z "$out" ] && ok || bad "no controls + SOC2_CROSSWALK=none skips the sample; rc=$rc out=$out"
sample_needed "$tmp/nope" "$tmp/pins-byo.yaml"
[ "$rc" != 0 ] && ok || bad "missing CONTROLS_DIR + crosswalk on the BYO release skips the sample; rc=$rc"
sample_needed "$tmp/noctl" "$tmp/pins-sample.yaml"
[ "$rc" = 0 ] && ok || bad "a crosswalk file declaring the sample release loads it; rc=$rc"
: >"$tmp/book.xlsx"
cp "$tmp/pins-sample.yaml" "$tmp/BOOK.XLSX"
sample_needed "$tmp/noctl" "$tmp/book.xlsx"
[ "$rc" != 0 ] && ok || bad "a workbook (.xlsx) does not pin the sample; rc=$rc"
sample_needed "$tmp/noctl" "$tmp/BOOK.XLSX"
[ "$rc" != 0 ] && ok || bad "classification is case-insensitive: .XLSX is a workbook; rc=$rc"
cp "$tmp/pins-sample.yaml" "$tmp/own.txt"
sample_needed "$tmp/noctl" "$tmp/own.txt"
[ "$rc" = 0 ] && ok || bad "a non-.xlsx file is read as YAML, as the CLI does; rc=$rc"
cp "$tmp/pins-byo.yaml" "$tmp/own-byo.txt"
sample_needed "$tmp/noctl" "$tmp/own-byo.txt"
[ "$rc" != 0 ] && ok || bad "a non-.xlsx file declaring the BYO release skips the sample; rc=$rc"
printf 'scf_release: test-2026.3\r\nother: 1\r\n' >"$tmp/crlf.yaml"
sample_needed "$tmp/noctl" "$tmp/crlf.yaml"
[ "$rc" = 0 ] && ok || bad "an unquoted CRLF value pins the sample; rc=$rc"
printf 'scf_release: test-2026.3\t# tab\n' >"$tmp/tab.yaml"
sample_needed "$tmp/noctl" "$tmp/tab.yaml"
[ "$rc" = 0 ] && ok || bad "a value followed by a tab pins the sample; rc=$rc"
printf 'scf_release: test-2026.3\t# tab comment\n' >"$tmp/tabcomment.yaml"
sample_needed "$tmp/noctl" "$tmp/tabcomment.yaml"
[ "$rc" = 0 ] && ok || bad "a value then TAB then a # comment pins the sample; rc=$rc"
printf 'scf_release: "test-2026.3"   \r\n' >"$tmp/quoted-crlf.yaml"
sample_needed "$tmp/noctl" "$tmp/quoted-crlf.yaml"
[ "$rc" = 0 ] && ok || bad "a quoted CRLF value with trailing spaces pins the sample; rc=$rc"
# must-skip: anything after the value that is not whitespace or a comment
printf 'scf_release: test-2026.3 extra\n' >"$tmp/trail1.yaml"
printf 'scf_release: "test-2026.3" extra\n' >"$tmp/trail2.yaml"
printf 'scf_release: test-2026.3\textra\n' >"$tmp/trail3.yaml"
printf 'scf_release: test-2026.3#x\n' >"$tmp/trail4.yaml"
printf 'scf_release: "test-2026.3'"'"'\n' >"$tmp/mixq.yaml"
printf 'scf_release: "test-2026.3\n' >"$tmp/unterm.yaml"
printf 'scf_release: test-2026.3"\n' >"$tmp/onesided.yaml"
printf "scf_release: 'test-2026.3\n" >"$tmp/unterm2.yaml"
printf 'scf_release: test-2026.3\n  continued\n' >"$tmp/cont.yaml"
printf 'scf_release: test-2026.3\n\n  continued\n' >"$tmp/cont2.yaml"
printf 'scf_release:test-2026.3\n' >"$tmp/nospace.yaml"
printf 'scf_release: test-2026.3\nother: 1\nscf_release: 2025.4\n' >"$tmp/dup.yaml"
printf 'scf_release: test-2026.3\rx\n' >"$tmp/midcr.yaml"
printf 'scf_release: "test-2026.3\\n"\n' >"$tmp/escape.yaml"
printf "scf_release: 'test-2026.3''x'\n" >"$tmp/sqescape.yaml"
for f in trail1 trail2 trail3 trail4 mixq unterm unterm2 onesided cont cont2 nospace dup midcr escape sqescape; do
    sample_needed "$tmp/noctl" "$tmp/$f.yaml"
    [ "$rc" != 0 ] && ok || bad "$f.yaml is ambiguous or has trailing content after the release and must not pin; rc=$rc"
done
# must-pin: unambiguous forms, plain, quoted both ways, comments, CRLF, a following unindented key
printf "scf_release: 'test-2026.3'\n" >"$tmp/pin-sq.yaml"
printf 'scf_release: test-2026.3\nversion: 1\n' >"$tmp/pin-next.yaml"
printf 'scf_release: test-2026.3\n\nversion: 1\n' >"$tmp/pin-blank.yaml"
printf '# header\nscf_release: "test-2026.3" # c\r\nversion: 1\r\n' >"$tmp/pin-crlf.yaml"
for f in pin-sq pin-next pin-blank pin-crlf; do
    sample_needed "$tmp/noctl" "$tmp/$f.yaml"
    [ "$rc" = 0 ] && ok || bad "$f.yaml is unambiguous and must pin; rc=$rc"
done
printf 'scf_release: "test-2026x3"\n' >"$tmp/lookalike.yaml"
sample_needed "$tmp/noctl" "$tmp/lookalike.yaml"
[ "$rc" != 0 ] && ok || bad "the release is compared exactly, not as a regex; rc=$rc"

# sample_release_loaded (#3126): keyed on the database, not on this boot
sample_loaded() { # SAMPLE_COUNT -> rc
    set +e
    PATH="$tmp/bin:$PATH" SAMPLE_COUNT="$1" PSQL_URL=x SCF_SAMPLE="$tmp/sample.json" \
        sh -c 'set -eu; . "$1"; sample_release_loaded' _ "$HELPER" >/dev/null 2>&1
    rc=$?
    set -e
}
sample_loaded 1
[ "$rc" = 0 ] && ok || bad "a sample in framework_versions reads as loaded; rc=$rc"
sample_loaded 0
[ "$rc" != 0 ] && ok || bad "no sample row reads as not loaded; rc=$rc"
set +e
out="$(PATH="$tmp/bin:$PATH" PSQL_FAIL=1 PSQL_URL=x SCF_SAMPLE="$tmp/sample.json" \
    sh -c 'set -eu; . "$1"; log() { echo "$*"; }; sample_release_loaded' _ "$HELPER" 2>&1)"
rc=$?
set -e
[ "$rc" != 0 ] && ok || bad "a failed lookup reads as not loaded; rc=$rc"
case "$out" in *"WARNING: could not check"*) ok ;; *) bad "a failed lookup logs a warning; got $out" ;; esac

# the first-install hint (#3126): with the sample not loaded it prints the
# load command first, then the existing import-crosswalk reminder
hint() { # SAMPLE_COUNT in_container(0|1) -> $out
    set +e
    out="$(env -u SOC2_CROSSWALK SOC2_CROSSWALK=none PATH="$tmp/bin:$PATH" SAMPLE_COUNT="$1" CALLS="$tmp/hint.calls" CROSSWALKS_DIR="$tmp/cw" PSQL_URL=x \
        SCF_SAMPLE="$tmp/sample.json" COMPOSE_ARGS="-f c.yml" BOOTSTRAP_SERVICE=svc \
        sh -c 'set -eu; . "$1"; log() { echo "$*"; }; if [ "$2" = 1 ]; then in_container() { return 0; }; else in_container() { return 1; }; fi; import_soc2_crosswalk' _ "$HELPER" "$2" 2>&1)"
    set -e
}
hint 0 0
case "$out" in *"atlas-cli catalog import-scf --keep-current $tmp/sample.json"*) ok ;; *) bad "hint prints the load command outside a container; got $out" ;; esac
loadpos="${out%%import-scf --keep-current*}"
hippos="${out%%import-crosswalk $tmp/cw/hipaa.yaml*}"
[ "${#loadpos}" -lt "${#hippos}" ] && ok || bad "the load command comes before the import-crosswalk lines; got $out"
hint 0 1
case "$out" in *"docker compose -f c.yml run --rm --entrypoint atlas-cli svc catalog import-scf --keep-current /repo/migrations/fixtures/scf-sample.json"*) ok ;; *) bad "hint prints the compose load command in a container; got $out" ;; esac
hint 1 0
case "$out" in *"import-scf --keep-current"*) bad "no load command when the sample is loaded; got $out" ;; *) ok ;; esac
case "$out" in *"import-crosswalk $tmp/cw/hipaa.yaml"*) ok ;; *) bad "the reminder still prints when the sample is loaded; got $out" ;; esac

# bootstrap.sh wiring: the sample load is gated, and the skip is logged
grep -q 'sample_release_needed' "$BOOT" && ok || bad "bootstrap.sh gates the sample on sample_release_needed"
grep -q 'not loading the bundled SCF sample' "$BOOT" && ok || bad "bootstrap.sh logs the sample skip"
grep -q 'BYO_CATALOG" = "1" \] && sample_release_loaded' "$BOOT" && ok || bad "the re-bind import is keyed on the sample being in the database"
grep -q 'SAMPLE_LOADED' "$BOOT" && bad "bootstrap.sh must not key the re-bind on this boot's decision" || ok

# bootstrap.sh wiring: sources the helper, and converge still excludes the bundled name
grep -q 'import_soc2_crosswalk' "$BOOT" && ok || bad "bootstrap.sh calls import_soc2_crosswalk"
grep -q -- '--exclude "\$SOC2_BUNDLED_NAME"' "$BOOT" && ok || bad "converge-crosswalks keeps excluding the bundled SOC 2 file"

echo "crosswalks_test: $pass passed, $fail failed"
[ "$fail" = 0 ]
