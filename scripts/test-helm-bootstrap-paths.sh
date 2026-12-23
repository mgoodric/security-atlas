#!/usr/bin/env bash
#
# test-helm-bootstrap-paths.sh — helm template test for the bootstrap path
# variables on the bootstrap Job (security-atlas#3163).
#
# bootstrap.sh reads SCF_CATALOG, CONTROLS_DIR and SOC2_CROSSWALK; the chart
# exposes them as bootstrap.scfCatalog / controlsDir / soc2Crosswalk.
#
#   1. defaults render Compose's defaults (SOC2_CROSSWALK empty).
#   2. values set render into the bootstrap Job env.
#   3. soc2Crosswalk=none renders the literal `none`.
#   4. values-production.yaml renders the same defaults.
#
# Needs helm on PATH. Exit 0 = all assertions pass, 1 = one failed.

set -euo pipefail

# CHART overrides the chart directory, to run the test against another copy.
chart="${CHART:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../deploy/helm" && pwd)}"
failures=0

render() {
  helm template t "$chart" --show-only templates/bootstrap-job.yaml "$@"
}

# expect_env NAME OUT VAR WANT: the value on the line after `- name: VAR`.
expect_env() {
  local name="$1" out="$2" var="$3" want="$4" got
  got="$(grep -A1 -E "^ +- name: ${var}\$" <<<"$out" | sed -n 's/^ *value: //p' || true)"
  if [ "$got" = "$want" ]; then
    echo "ok   $name: $var=$want"
  else
    echo "FAIL $name: $var=${got:-<absent>}, want $want"
    failures=$((failures + 1))
  fi
}

out="$(render)"
expect_env defaults "$out" SCF_CATALOG '"/repo/migrations/fixtures/scf-sample.json"'
expect_env defaults "$out" CONTROLS_DIR '"/repo/controls/soc2"'
expect_env defaults "$out" SOC2_CROSSWALK '""'

out="$(render --set bootstrap.scfCatalog=/data/scf.xlsx \
  --set bootstrap.controlsDir=/data/controls \
  --set bootstrap.soc2Crosswalk=/data/soc2.yaml)"
expect_env set "$out" SCF_CATALOG '"/data/scf.xlsx"'
expect_env set "$out" CONTROLS_DIR '"/data/controls"'
expect_env set "$out" SOC2_CROSSWALK '"/data/soc2.yaml"'

out="$(render --set bootstrap.soc2Crosswalk=none)"
expect_env none "$out" SOC2_CROSSWALK '"none"'

out="$(render -f "$chart/values-production.yaml")"
expect_env production "$out" CONTROLS_DIR '"/repo/controls/soc2"'
expect_env production "$out" SCF_CATALOG '"/repo/migrations/fixtures/scf-sample.json"'
expect_env production "$out" SOC2_CROSSWALK '""'

if [ "$failures" -ne 0 ]; then
  echo "$failures assertion(s) failed"
  exit 1
fi
echo "all assertions passed"
