#!/usr/bin/env bash
#
# test-helm-database-url.sh — helm template test for the atlas server's
# second database connection (security-atlas#3289).
#
#   1. by default DATABASE_URL comes from the Secret key the migration Job
#      uses, and the in-process backup is off.
#   2. with secrets.existingSecret, from that Secret.
#   3. an atlas.extraEnv DATABASE_URL leaves exactly one entry: the
#      operator's. Two entries of one name make the API refuse the upgrade.
#   4. an unrelated extraEnv entry, or the OIDC key mount, keeps it.
#
# Needs helm on PATH. Exit 0 = all assertions pass, 1 = one failed.

set -euo pipefail

chart="$(cd "$(dirname "${BASH_SOURCE[0]}")/../deploy/helm" && pwd)"
failures=0

render() {
  helm template t "$chart" --show-only templates/atlas-deployment.yaml "$@"
}

check() {
  local name="$1" got="$2" want="$3"
  if [ "$got" = "$want" ]; then
    echo "ok   $name"
  else
    echo "FAIL $name: got '$got', want '$want'"
    failures=$((failures + 1))
  fi
}

entries() { grep -cE '^ +- name: DATABASE_URL$' <<<"$1" || true; }

# The five lines of the chart's own entry, flattened.
entry() {
  grep -A4 -E '^ +- name: DATABASE_URL$' <<<"$1" | tr -d ' ' | tr '\n' ' ' || true
}

from_secret() {
  echo "-name:DATABASE_URL valueFrom: secretKeyRef: name:$1 key:DATABASE_URL_MIGRATE "
}

out="$(render)"
check "default: one entry" "$(entries "$out")" 1
check "default: from the chart Secret" "$(entry "$out")" "$(from_secret t-security-atlas-secrets)"

job="$(helm template t "$chart" --show-only templates/migrate-job.yaml)"
check "migrate Job reads the same key" \
  "$(entry "$job" | grep -o 'name:t-security-atlas-secrets key:DATABASE_URL_MIGRATE' || true)" \
  "name:t-security-atlas-secrets key:DATABASE_URL_MIGRATE"

cm="$(helm template t "$chart" --show-only templates/configmap.yaml)"
check "backup off" "$(grep -cE '^ +ATLAS_BACKUP_ENABLED: "false"$' <<<"$cm" || true)" 1

out="$(render --set secrets.existingSecret=mine)"
check "existingSecret" "$(entry "$out")" "$(from_secret mine)"

out="$(render --set 'atlas.extraEnv[0].name=DATABASE_URL' --set 'atlas.extraEnv[0].value=postgres://own')"
check "extraEnv DATABASE_URL: one entry" "$(entries "$out")" 1
check "extraEnv DATABASE_URL: the operator's" \
  "$(grep -A1 -E '^ +- name: DATABASE_URL$' <<<"$out" | grep -c 'value: postgres://own' || true)" 1
check "extraEnv DATABASE_URL: no secretKeyRef" "$(grep -c 'DATABASE_URL_MIGRATE' <<<"$out" || true)" 0

out="$(render --set 'atlas.extraEnv[0].name=OTHER' --set 'atlas.extraEnv[0].value=x')"
check "unrelated extraEnv: entry kept" "$(entries "$out")" 1
check "unrelated extraEnv: rendered" "$(grep -cE '^ +- name: OTHER$' <<<"$out" || true)" 1

out="$(render --set oidc.secretKey.existingSecret=atlas-oidc-key)"
check "OIDC key mount: entry kept" "$(entries "$out")" 1
check "OIDC key mount: file env kept" "$(grep -cE '^ +- name: ATLAS_OIDC_SECRET_KEY_FILE$' <<<"$out" || true)" 1

out="$(render -f "$chart/values-production.yaml")"
check "production: from its Secret" "$(entry "$out")" "$(from_secret security-atlas-prod-secrets)"

if [ "$failures" -ne 0 ]; then
  echo "$failures assertion(s) failed"
  exit 1
fi
echo "all helm DATABASE_URL assertions passed"
