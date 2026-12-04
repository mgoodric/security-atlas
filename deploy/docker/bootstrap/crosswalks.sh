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
# Callers set: CROSSWALKS_DIR PSQL_URL COMPOSE_ARGS BOOTSTRAP_SERVICE and the
# functions log, in_container.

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
