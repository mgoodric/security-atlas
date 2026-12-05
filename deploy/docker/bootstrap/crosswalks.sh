# shellcheck shell=sh
# security-atlas — the SOC 2 crosswalk phase of bootstrap.sh (#3125).
#
# Sourced (not executed) by bootstrap.sh. Lives in its own file so
# scripts/crosswalks_test.sh can run it against stub `atlas-cli` / `psql`.
#
# SOC2_CROSSWALK picks the crosswalk imported for `soc2`:
#   unset / empty   the bundled $CROSSWALKS_DIR/soc2-tsc-2017.yaml (default)
#   <path>          that file, in place of the bundled one
#   none            import no SOC 2 crosswalk
# Choose before the first boot: a later change does not take back what earlier
# boots imported. An import retires only the edges its own file wrote, matched
# by file name (#1971; ownsEdge in internal/api/soc2import/import.go, the
# Source set in loader.go), so a differently named file updates the edges it
# shares with the earlier one (unless its source_attribution ranks lower than
# the stored edge's; those are skipped) and adds its own, and the earlier
# file's other edges stay. A file named soc2-tsc-2017.yaml counts as the bundled one.
#
# Callers set: CROSSWALKS_DIR PSQL_URL COMPOSE_ARGS BOOTSTRAP_SERVICE
# SCF_SAMPLE CONTROLS_DIR and the functions log, in_container.

# The bundled file's name. converge-crosswalks always excludes it: with a BYO
# SOC 2 crosswalk the bundled file must never be re-imported over it, and
# with `none` it must not arrive through the converge pass either.
SOC2_BUNDLED_NAME="soc2-tsc-2017.yaml"

import_soc2_crosswalk() {
    _soc2_src="${SOC2_CROSSWALK:-$CROSSWALKS_DIR/$SOC2_BUNDLED_NAME}"
    _soc2_present="$(psql "$PSQL_URL" -tAc "SELECT count(*) FROM frameworks WHERE slug = 'soc2'")"
    if [ "$_soc2_src" = "none" ]; then
        log "SOC2_CROSSWALK=none: importing no SOC 2 crosswalk"
    else
        if [ ! -e "$_soc2_src" ]; then
            log "ERROR: SOC2_CROSSWALK file not found: $_soc2_src (set it to a crosswalk file, or to 'none' to skip)"
            return 1
        fi
        if [ ! -f "$_soc2_src" ]; then
            log "ERROR: SOC2_CROSSWALK is not a regular file: $_soc2_src (set it to a crosswalk file, or to 'none' to skip)"
            return 1
        fi
        if [ ! -r "$_soc2_src" ]; then
            log "ERROR: SOC2_CROSSWALK file is not readable: $_soc2_src (set it to a crosswalk file, or to 'none' to skip)"
            return 1
        fi
        log "importing SOC 2 crosswalk from $_soc2_src ..."
        atlas-cli catalog import-crosswalk "$_soc2_src" || return 1
    fi
    if [ "$_soc2_present" = "0" ]; then
        # #3126: the bundled crosswalks declare the sample's release, so they
        # fail until it is loaded; an install that skipped it prints the load
        # command first.
        if [ -n "$(sample_release_name)" ] && ! sample_release_loaded; then
            if in_container; then
                log "the bundled crosswalks below declare SCF release $(sample_release_name), which is not loaded; load it first, from the repo root:"
                log "  docker compose $COMPOSE_ARGS run --rm --entrypoint atlas-cli $BOOTSTRAP_SERVICE catalog import-scf --keep-current /repo/migrations/fixtures/scf-sample.json"
            else
                log "the bundled crosswalks below declare SCF release $(sample_release_name), which is not loaded; load it first:"
                log "  atlas-cli catalog import-scf --keep-current $SCF_SAMPLE"
            fi
        fi
        if in_container; then
            log "other bundled framework crosswalks are not imported; to add one, run from the repo root:"
        else
            log "other bundled framework crosswalks are not imported; to add one, run:"
        fi
        for cw in "$CROSSWALKS_DIR"/*.yaml; do
            [ "$(basename "$cw")" = "$SOC2_BUNDLED_NAME" ] && continue
            if in_container; then
                log "  docker compose $COMPOSE_ARGS run --rm --entrypoint atlas-cli $BOOTSTRAP_SERVICE catalog import-crosswalk /repo/data/crosswalks/$(basename "$cw")"
            else
                log "  atlas-cli catalog import-crosswalk $cw"
            fi
        done
    fi
}

# security-atlas#3126: the release name the bundled sample declares, read
# from $SCF_SAMPLE (JSON `release_version`). Prints nothing if unreadable.
sample_release_name() {
    [ -r "${SCF_SAMPLE:-}" ] || return 0
    sed -n 's/^[[:space:]]*"release_version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$SCF_SAMPLE" | head -n 1
}

# security-atlas#3126: is the sample release in the database right now?
# Returns 0 when it is. The re-bind import and the first-install hint key on
# this, not on what this boot decided, so a boot that skips the load still
# re-binds on an install whose sample is already loaded.
sample_release_loaded() {
    _sl_rel="$(sample_release_name)"
    [ -n "$_sl_rel" ] || return 1
    _sl_n="$(psql "$PSQL_URL" -tAc "SELECT count(*) FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.version = '$_sl_rel'")" || {
        # A failed lookup reads as "not loaded", the safe side, but say so:
        # it skips the re-bind import and prints the load hint.
        log "WARNING: could not check whether SCF release $_sl_rel is loaded (psql failed); treating it as not loaded"
        return 1
    }
    [ "${_sl_n:-0}" != "0" ]
}

# security-atlas#3126: the top-level `scf_release:` value of a crosswalk
# YAML file, or nothing when it is absent or anything about it is ambiguous.
# Only an unambiguous reading may pin the sample, because loading it is
# permanent; so when in doubt this prints nothing. It prints a value only if:
#   - exactly one column-0 `scf_release:` line exists (a duplicate key is
#     ambiguous);
#   - `scf_release:` is followed by at least one space;
#   - the value is bare (no quote character anywhere in it) or wrapped in a
#     matching "..." (no backslash) or '...';
#   - after the value come only whitespace, or whitespace and a `# comment`;
#   - the next non-blank line is not indented (an indented line would
#     continue a plain scalar).
# Only a trailing CR is stripped (CRLF files); a CR inside the value stays
# in it and so never equals a release name.
crosswalk_declared_release() {
    awk -v sq="'" '
    { line = $0; sub(/\r$/, "", line) }
    pending && line !~ /^[ \t]*$/ { if (line ~ /^[ \t]/) bad = 1; pending = 0 }
    line ~ /^scf_release:/ { count++; decl = line; pending = 1 }
    END {
        if (count != 1 || bad) exit
        rest = substr(decl, length("scf_release:") + 1)
        if (rest !~ /^ /) exit
        sub(/^ +/, "", rest)
        first = substr(rest, 1, 1)
        if (first == "\"") {
            if (!match(rest, /^"[^"\\]*"/)) exit
            v = substr(rest, 2, RLENGTH - 2)
        } else if (first == sq) {
            if (!match(rest, "^" sq "[^" sq "]*" sq)) exit
            v = substr(rest, 2, RLENGTH - 2)
        } else {
            if (!match(rest, /^[^ \t]+/)) exit
            v = substr(rest, 1, RLENGTH)
            if (index(v, "\"") || index(v, sq)) exit
        }
        tail = substr(rest, RLENGTH + 1)
        if (tail !~ /^[ \t]*$/ && tail !~ /^[ \t]+#/) exit
        print v
    }' "$1"
}

# security-atlas#3126: does anything bootstrap seeds pin to the SCF sample
# release? Returns 0 when something does and prints the reason on stdout.
# When the gate cannot tell it errs toward SKIPPING: loading the sample is
# permanent (only SQL removes it), while a needed sample that was skipped
# fails loudly (import-crosswalk refuses an unloaded declared release, #1774)
# and one `import-scf --keep-current` plus a re-run recovers.
#   - stock controls: CONTROLS_DIR holds at least one */control.yaml (the
#     same test the controls phase uses);
#   - the SOC 2 crosswalk: SOC2_CROSSWALK unset or empty (the bundled file,
#     which declares the sample's release); or a path to a file whose
#     top-level `scf_release:` names the sample's release. Files are
#     classified as import-crosswalk does: only a case-insensitive .xlsx is
#     a workbook (its release comes from a sheet name, and no realistic
#     workbook pins the sample), every other file is read as YAML.
#     `none` imports nothing.
# Stock policies are not seeded by bootstrap.sh (no phase reads them; an
# operator runs `atlas-cli policy seed-stock` afterwards), so they are not an
# input here.
# Callers set: CONTROLS_DIR SCF_SAMPLE (SOC2_CROSSWALK is read from the
# environment).
sample_release_needed() {
    if ls "$CONTROLS_DIR"/*/control.yaml >/dev/null 2>&1; then
        echo "the stock controls under $CONTROLS_DIR"
        return 0
    fi
    if [ -z "${SOC2_CROSSWALK:-}" ]; then
        echo "the bundled SOC 2 crosswalk"
        return 0
    fi
    if [ "$SOC2_CROSSWALK" != "none" ] && [ -f "$SOC2_CROSSWALK" ]; then
        case "$(printf '%s' "$SOC2_CROSSWALK" | tr '[:upper:]' '[:lower:]')" in
        *.xlsx) return 1 ;;
        esac
        _sample_rel="$(sample_release_name)"
        _declared="$(crosswalk_declared_release "$SOC2_CROSSWALK")"
        if [ -n "$_sample_rel" ] && [ "$_declared" = "$_sample_rel" ]; then
            echo "$SOC2_CROSSWALK, which declares scf_release $_sample_rel"
            return 0
        fi
    fi
    return 1
}
