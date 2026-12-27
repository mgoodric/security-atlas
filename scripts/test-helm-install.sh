#!/usr/bin/env bash
#
# test-helm-install.sh — helm template test for what a fresh install needs
# (security-atlas#3295): published image names, a migration Job that uses no
# object of the release, non-root users and their volume groups, and the OAuth
# signing key with one and several replicas.
#
# scripts/test-helm-kind.sh runs the chart; this pins what kind cannot show
# (its volumes are world-writable, so fsGroup is not exercised there).
#
# Needs helm on PATH. Exit 0 = all assertions pass, 1 = one failed.

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
chart="${CHART:-$root/deploy/helm}"
failures=0

check() {
  local name="$1" got="$2" want="$3"
  if [ "$got" = "$want" ]; then
    echo "ok   $name"
  else
    echo "FAIL $name: got '$got', want '$want'"
    failures=$((failures + 1))
  fi
}
render() { helm template t "$chart" "$@"; }
only() {
  local tpl="$1"
  shift
  render --show-only "templates/$tpl" "$@"
}
count() { grep -cE -- "$2" <<<"$1" || true; }
renders() { if render "$@" >/dev/null 2>&1; then echo yes; else echo no; fi; }

version="$(sed -n 's/^appVersion: "\([^"]*\)".*/\1/p' "$chart/Chart.yaml")"
check "release-please rewrites appVersion" \
  "$(grep -cE '^appVersion: "[0-9]+\.[0-9]+\.[0-9]+" # x-release-please-version$' "$chart/Chart.yaml" || true)" 1
check "release-please is given Chart.yaml" \
  "$(grep -c '"path": "deploy/helm/Chart.yaml"' "$root/release-please-config.json" || true)" 1

# The names container-publish.yml pushes.
r=ghcr.io/mgoodric/security-atlas
check "atlas image" "$(count "$(only atlas-deployment.yaml)" "image: \"$r:$version\"")" 1
check "web image" "$(count "$(only web-deployment.yaml)" "image: \"$r-web:$version\"")" 1
for job in migrate bootstrap; do
  check "$job image" "$(count "$(only "$job-job.yaml")" "image: \"$r-bootstrap:$version\"")" 1
done

m="$(only migrate-job.yaml)"
check "migrate: runs migrate.sh" "$(count "$m" 'command: \["/bootstrap/migrate.sh"\]')" 1
check "migrate: stays pre-install" "$(count "$m" '"helm.sh/hook": pre-install,pre-upgrade')" 1
check "migrate: no ConfigMap" "$(count "$m" 'configMapKeyRef|configMapRef')" 0
check "migrate: no chart ServiceAccount" "$(count "$m" 'serviceAccountName')" 0
check "migrate: hook Secret" "$(count "$m" 'name: t-security-atlas-migrate$')" 3
s="$(only migrate-secret.yaml)"
check "hook Secret is a hook before the Job" "$(count "$s" '"helm.sh/hook-weight": "-10"')" 1
check "release Secret is not a hook" "$(count "$(only secret.yaml)" 'helm.sh/hook')" 0
check "existingSecret: no hook Secret" \
  "$(count "$(render --set secrets.existingSecret=mine)" '"helm.sh/hook-weight": "-10"')" 0
check "existingSecret: migrate reads it" \
  "$(count "$(only migrate-job.yaml --set secrets.existingSecret=mine)" 'name: mine$')" 2
check "own ServiceAccount: migrate uses it" \
  "$(count "$(only migrate-job.yaml --set serviceAccount.create=false --set serviceAccount.name=own)" 'serviceAccountName: own')" 1

b="$(only bootstrap-job.yaml)"
check "bootstrap: post-install" "$(count "$b" '"helm.sh/hook": post-install,post-upgrade')" 1
check "bootstrap: no bootstrap token" "$(count "$b" 'name: ATLAS_BOOTSTRAP_TOKEN')" 0

cm="$(only configmap.yaml)"
url='"http://t-security-atlas-atlas:8080"'
check "issuer is the URL bootstrap uses" "$(count "$cm" "ATLAS_ISSUER_URL: $url")" 1
check "one token per bundle fits the rate limit" "$(count "$cm" 'ATLAS_OAUTH_TOKEN_RATE_PER_MIN: "600"')" 1
check "bootstrap URL" "$(count "$cm" "ATLAS_HTTP_URL: $url")" 1

# #3524: with an Ingress, browser-facing links use its host, not the issuer.
public() {
  only configmap.yaml "$@" | sed -n 's/^ *ATLAS_PUBLIC_BASE_URL_DEFAULT: //p'
}
ing=(--set ingress.enabled=true --set ingress.host=grc.example.test)
check "no Ingress: no public URL" "$(public)" ""
check "Ingress: public URL" "$(public "${ing[@]}")" '"http://grc.example.test"'
check "Ingress with cert-manager: https" \
  "$(public "${ing[@]}" --set ingress.certManager.enabled=true)" '"https://grc.example.test"'
check "Ingress with a TLS Secret: https" \
  "$(public "${ing[@]}" --set ingress.tls.existingSecret=mine)" '"https://grc.example.test"'
check "default bearer key is long enough to boot" \
  "$(only secret.yaml | sed -n 's/^ *BEARER_HASH_KEY: "\(.*\)"/\1/p' | awk '{print (length($0) >= 32) ? "yes" : "no"}')" yes

users() { grep -E '^ +runAsUser: ' <<<"$1" | awk '{print $2}' | tr '\n' ' ' || true; }
check "atlas users (bucket init, atlas)" "$(users "$(only atlas-deployment.yaml)")" "65532 65532 "
check "web listens on every address" "$(count "$(only web-deployment.yaml)" 'value: "::"')" 1
own="$(only web-deployment.yaml --set 'web.extraEnv[0].name=HOSTNAME' --set 'web.extraEnv[0].value=0.0.0.0')"
check "web HOSTNAME in extraEnv: one entry" "$(count "$own" 'name: HOSTNAME$')" 1
check "web HOSTNAME in extraEnv: the operator's" "$(count "$own" 'value: 0.0.0.0$')" 1
own="$(only atlas-deployment.yaml --set 'atlas.extraEnv[0].name=ATLAS_KEYSTORE_PATH' --set 'atlas.extraEnv[0].value=/own')"
check "atlas key path in extraEnv: one entry" "$(count "$own" 'name: ATLAS_KEYSTORE_PATH$')" 1
check "atlas key path in extraEnv: the operator's" "$(count "$own" 'value: /own$')" 1
check "web user" "$(users "$(only web-deployment.yaml)")" "1000 "
check "nats user" "$(users "$(only nats-statefulset.yaml)")" "1000 "
check "minio user" "$(users "$(only minio-deployment.yaml)")" "65532 "
check "migrate user" "$(users "$m")" "70 "
check "bootstrap user" "$(users "$b")" "70 "
# atlas, web, nats, minio, migrate, bootstrap.
check "runAsNonRoot stays on every pod" "$(count "$(render)" 'runAsNonRoot: true')" 6
check "securityContext can be cleared" "$(users "$(only web-deployment.yaml --set web.securityContext=null)")" ""

key() { only secret.yaml "$@" | sed -n 's/^ *BEARER_HASH_KEY: "\(.*\)"/\1/p'; }
one="$(key)"
check "bearer key generated" "${#one}" 64
check "bearer key differs between renders" "$([ "$one" != "$(key)" ] && echo yes)" yes
check "bearer key set by the operator" "$(key --set secrets.bearerHashKey=0123456789abcdef0123456789abcdef)" \
  0123456789abcdef0123456789abcdef
cred() { key=$1; shift; only secret.yaml "$@" | sed -n "s/^ *$key: \"\(.*\)\"/\1/p"; }
for c in bootstrapToken:ATLAS_BOOTSTRAP_TOKEN:64 defaultUserPassword:ATLAS_DEFAULT_USER_PASSWORD:32; do
  IFS=: read -r name k len <<<"$c"
  one="$(cred "$k")"
  check "$name generated" "${#one}" "$len"
  check "$name differs between renders" "$([ "$one" != "$(cred "$k")" ] && echo yes)" yes
  check "$name set by the operator" "$(cred "$k" --set "secrets.$name=chosen-by-the-operator")" chosen-by-the-operator
done
off="$(only secret.yaml --set secrets.bootstrapToken=none)"
check "bootstrapToken=none renders an empty token" "$(count "$off" 'ATLAS_BOOTSTRAP_TOKEN: ""$')" 1
check "bootstrapToken=none leaves the password" \
  "$(cred ATLAS_DEFAULT_USER_PASSWORD --set secrets.bootstrapToken=none | awk '{print length($0)}')" 32
for v in None ' NONE '; do
  check "bootstrapToken='$v' is none" \
    "$(count "$(only secret.yaml --set-string "secrets.bootstrapToken=$v")" 'ATLAS_BOOTSTRAP_TOKEN: ""$')" 1
done
# Without a cluster the generated BEARER_HASH_KEY, which keys the checksums,
# differs per render, so comparisons set it. The kind test checks that an
# upgrade of a fresh install restarts nothing.
fixed=(--set secrets.bearerHashKey=0123456789abcdef0123456789abcdef)
sum() { only atlas-deployment.yaml "${fixed[@]}" "$@" | sed -n 's/^ *checksum\/secret-values: //p'; }
check "secret checksum is stable while other values are generated" "$(sum)" "$(sum)"
check "secret checksum is keyed with the bearer key" \
  "$([ "$(sum)" != "$(sum --set secrets.bearerHashKey=fedcba9876543210fedcba9876543210)" ] && echo yes)" yes
check "secret checksum present" "$([ -n "$(sum)" ] && echo yes)" yes
check "secret checksum changes with none" \
  "$([ "$(sum)" != "$(sum --set secrets.bootstrapToken=none)" ] && echo yes)" yes
check "existingSecret: no secret checksum" "$(sum --set secrets.existingSecret=mine)" ""
msum() { only minio-deployment.yaml "${fixed[@]}" "$@" | sed -n 's/^ *checksum\/root-credentials: //p'; }
check "minio checksum present" "$([ -n "$(msum)" ] && echo yes)" yes
check "minio checksum changes with its password" \
  "$([ "$(msum)" != "$(msum --set secrets.minioRootPassword=other-password)" ] && echo yes)" yes
check "minio checksum is keyed with the bearer key" \
  "$([ "$(msum)" != "$(msum --set secrets.bearerHashKey=fedcba9876543210fedcba9876543210)" ] && echo yes)" yes
check "minio checksum ignores the bootstrap token" "$(msum --set secrets.bootstrapToken=none)" "$(msum)"
check "existingSecret: no minio checksum" "$(msum --set secrets.existingSecret=mine)" ""
refused() { # values...
  local out
  if out="$(helm template atlas "$chart" "$@" 2>&1)"; then
    echo rendered
  else
    grep -o 'secrets\.[A-Za-z]* is the published placeholder' <<<"$out"
  fi
}
for name in bearerHashKey bootstrapToken defaultUserPassword; do
  check "old values: $name=changeme refused" "$(refused --set "secrets.$name=changeme")" \
    "secrets.$name is the published placeholder"
done
check "existingSecret: no Secret, inline values ignored" \
  "$(refused --set secrets.existingSecret=mine --set secrets.bootstrapToken=changeme)" rendered
check "existingSecret: nothing generated" \
  "$(count "$(helm template atlas "$chart" --set secrets.existingSecret=mine)" 'ATLAS_DEFAULT_USER_PASSWORD: "')" 0

for t in atlas:atlas-deployment nats:nats-statefulset minio:minio-deployment; do
  check "${t%:*}: no fsGroup when the platform picks the user" \
    "$(count "$(only "${t#*:}.yaml" --set "${t%:*}.securityContext=null")" 'fsGroup:')" 0
done
check "atlas fsGroup" "$(count "$(only atlas-deployment.yaml)" 'fsGroup: 65532')" 1
check "nats fsGroup" "$(count "$(only nats-statefulset.yaml)" 'fsGroup: 1000')" 1
check "minio fsGroup" "$(count "$(only minio-deployment.yaml)" 'fsGroup: 65532')" 1
for t in atlas-deployment nats-statefulset minio-deployment; do
  check "$t: an explicit fsGroup wins" \
    "$(count "$(only "$t.yaml" --set podSecurityContext.fsGroup=4242)" 'fsGroup: 4242')" 1
done

d="$(only atlas-deployment.yaml)"
check "one replica: key PVC" "$(count "$d" 'claimName: t-security-atlas-oauth-keys')" 1
check "one replica: old pod stops first" "$(count "$d" 'maxSurge: 0')" 1
check "one replica: key directory" "$(count "$d" 'value: /var/lib/atlas-keys/keys')" 1
check "one replica: PVC is ReadWriteOnce" "$(count "$(only oauth-keys-pvc.yaml)" 'ReadWriteOnce')" 1
check "persistence off: emptyDir, no PVC" \
  "$(count "$(render --set oauth.signingKey.persistence.enabled=false)" 'oauth-keys')" 0

check "two replicas without a Secret refused" "$(renders --set atlas.replicaCount=2)" no
msg="$(render --set atlas.replicaCount=2 2>&1 || true)"
check "refusal names the setting" "$(count "$msg" 'oauth.signingKey.existingSecret')" 1
with=(--set atlas.replicaCount=2 --set oauth.signingKey.existingSecret=keys)
check "two replicas with a Secret" "$(renders "${with[@]}")" yes
d="$(only atlas-deployment.yaml "${with[@]}")"
check "Secret: mounted 0440" "$(count "$d" 'defaultMode: 0440')" 1
check "Secret: read-only" "$(count "$d" 'readOnly: true')" 1
check "Secret: key directory" "$(count "$d" 'value: /var/lib/atlas-keys$')" 1
check "Secret: no PVC" "$(count "$(render "${with[@]}")" 'oauth-keys')" 0
check "Secret: default rolling update" "$(count "$d" 'maxSurge')" 0

check "production renders" "$(renders -f "$chart/values-production.yaml")" yes
check "production without the key Secret refused" \
  "$(renders -f "$chart/values-production.yaml" --set oauth.signingKey.existingSecret=)" no
check "the chart renders no private key" \
  "$(count "$(render)$(render -f "$chart/values-production.yaml")" 'PRIVATE KEY')" 0

if [ "$failures" -ne 0 ]; then
  echo "$failures assertion(s) failed"
  exit 1
fi
echo "all helm install assertions passed"
