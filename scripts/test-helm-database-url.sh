#!/usr/bin/env bash
#
# test-helm-database-url.sh — helm template test for the atlas server's
# database connections (security-atlas#3289).
#
#   1. by default DATABASE_URL comes from the Secret key the migration Job
#      uses, and the in-process backup is off.
#   2. with secrets.existingSecret, from that Secret.
#   3. an atlas.extraEnv DATABASE_URL leaves exactly one entry: the
#      operator's. Two entries of one name make the API refuse the upgrade.
#   4. an unrelated extraEnv entry, or the OIDC key mount, keeps it.
#   5. DATABASE_URL_APP is required from the Secret the same way.
#   6. atlas images 1.18.0 to 2.1.0 are refused, except where the operator
#      asked for backups or set DATABASE_URL.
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

job="$(helm template t "$chart" --show-only templates/bootstrap-job.yaml)"
check "bootstrap Job reads the same key" \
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

app_entries() { grep -cE '^ +- name: DATABASE_URL_APP$' <<<"$1" || true; }
app_entry() {
  grep -A4 -E '^ +- name: DATABASE_URL_APP$' <<<"$1" | tr -d ' ' | tr '\n' ' ' || true
}
app_from_secret() {
  echo "-name:DATABASE_URL_APP valueFrom: secretKeyRef: name:$1 key:DATABASE_URL_APP "
}

out="$(render)"
check "app DSN: from the chart Secret" "$(app_entry "$out")" "$(app_from_secret t-security-atlas-secrets)"
out="$(render --set secrets.existingSecret=mine)"
check "app DSN: from existingSecret" "$(app_entry "$out")" "$(app_from_secret mine)"
out="$(render --set 'atlas.extraEnv[0].name=DATABASE_URL_APP' --set 'atlas.extraEnv[0].value=postgres://app')"
check "app DSN in extraEnv: one entry" "$(app_entries "$out")" 1
check "app DSN in extraEnv: the operator's" \
  "$(grep -A1 -E '^ +- name: DATABASE_URL_APP$' <<<"$out" | grep -c 'value: postgres://app' || true)" 1
check "app DSN in extraEnv: DATABASE_URL kept" "$(entries "$out")" 1

renders() {
  if render "$@" >/dev/null 2>&1; then echo yes; else echo no; fi
}
# #3308: the server only runs as atlas_app, so the chart refuses another name.
check "appUser other than atlas_app refused" "$(renders --set postgres.appUser=someone)" no
check "appUser atlas_app renders" "$(renders --set postgres.appUser=atlas_app)" yes
for tag in 1.18.0 v1.18.0 1.21.0 2.0.3 2.1.0 v2.1.0 2.1 1.18 1 2 v2; do
  check "image $tag refused" "$(renders --set-string "image.tag=$tag")" no
done
for tag in 1.5.0 1.17.9 2.1.1 2.2.0 v3.0.0 3 latest edge main-abc1234; do
  check "image $tag accepted" "$(renders --set-string "image.tag=$tag")" yes
done
check "atlas.image.tag refused too" "$(renders --set-string atlas.image.tag=2.1.0)" no
check "atlas.image.tag overrides image.tag" \
  "$(renders --set-string image.tag=2.1.0 --set-string atlas.image.tag=2.2.0)" yes
refusal="$(render --set-string image.tag=2.1.0 2>&1 || true)"
check "refusal says why" "$(grep -c 'would start backups' <<<"$refusal" || true)" 1
check "refused image, backups asked for" \
  "$(renders --set-string image.tag=2.1.0 --set 'atlas.extraEnv[0].name=ATLAS_BACKUP_ENABLED' --set-string 'atlas.extraEnv[0].value=true')" yes
check "refused image, backups asked off" \
  "$(renders --set-string image.tag=2.1.0 --set 'atlas.extraEnv[0].name=ATLAS_BACKUP_ENABLED' --set-string 'atlas.extraEnv[0].value=false')" no
check "refused image, own DATABASE_URL" \
  "$(renders --set-string image.tag=2.1.0 --set 'atlas.extraEnv[0].name=DATABASE_URL' --set 'atlas.extraEnv[0].value=postgres://own')" yes

check "empty app DSN in extraEnv refused" \
  "$(renders --set 'atlas.extraEnv[0].name=DATABASE_URL_APP' --set-string 'atlas.extraEnv[0].value=')" no
check "app DSN in extraEnv from a Secret" \
  "$(renders --set 'atlas.extraEnv[0].name=DATABASE_URL_APP' --set 'atlas.extraEnv[0].valueFrom.secretKeyRef.name=s' --set 'atlas.extraEnv[0].valueFrom.secretKeyRef.key=k')" yes

# #3295: the chart's appVersion is rewritten at each release. Both a 2.x and a
# 3.x successor of 2.1.0 must render by default and keep 2.1.0 refused.
for next in 2.2.0 3.0.0; do
  other="$(mktemp -d)"
  cp -R "$chart/." "$other/"
  sed "s/^appVersion: .*/appVersion: \"$next\"/" "$chart/Chart.yaml" >"$other/Chart.yaml"
  as() { if helm template t "$other" "$@" >/dev/null 2>&1; then echo yes; else echo no; fi; }
  check "appVersion $next: default renders" "$(as)" yes
  check "appVersion $next: 2.1.0 refused" "$(as --set-string image.tag=2.1.0)" no
  # "2" still points at 2.1.0 unless the next release is a 2.x.
  want=no
  [ "${next%%.*}" = 2 ] && want=yes
  check "appVersion $next: tag 2" "$(as --set-string image.tag=2)" "$want"
  rm -rf "$other"
done

# helm template skips NOTES.txt, and helm 3 wants a cluster even for a client
# dry run, so render it as a value of a ConfigMap in a copy of the chart.
copy="$(mktemp -d)"
trap 'rm -rf "$copy"' EXIT
cp -R "$chart/." "$copy/"
cp "$chart/templates/NOTES.txt" "$copy/notes.tpl"
cat >"$copy/templates/notes-test.yaml" <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: notes-test
data:
  notes: |
{{ tpl (.Files.Get "notes.tpl") . | indent 4 }}
YAML
notes() { helm template t "$copy" --show-only templates/notes-test.yaml "$@"; }
says() { grep -c "$2" <<<"$1" || true; }
on=(--set 'atlas.extraEnv[0].name=ATLAS_BACKUP_ENABLED' --set-string 'atlas.extraEnv[0].value=true')
out="$(notes)"
check "notes: backup off" "$(says "$out" 'backup is OFF')" 1
check "notes: version tag, no warning" "$(says "$out" 'is not a version')" 0
out="$(notes "${on[@]}")"
check "notes: backup on" "$(says "$out" 'backup is ON')" 1
check "notes: backup on, not also off" "$(says "$out" 'backup is OFF')" 0
out="$(notes --set-string image.tag=2.1.0 --set 'atlas.extraEnv[0].name=DATABASE_URL' --set 'atlas.extraEnv[0].value=postgres://own')"
check "notes: old image, own DSN: backup on" "$(says "$out" 'backup is ON')" 1
out="$(notes --set-string image.tag=latest)"
check "notes: floating tag warns" "$(says "$out" 'is not a version')" 1

if [ "$failures" -ne 0 ]; then
  echo "$failures assertion(s) failed"
  exit 1
fi
echo "all helm DATABASE_URL assertions passed"
