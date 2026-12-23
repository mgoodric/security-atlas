#!/usr/bin/env bash
#
# test-helm-kind.sh — install and upgrade the chart on a throwaway kind
# cluster (security-atlas#3295).
#
#   1. `helm install --wait` with the default values finishes on a new cluster:
#      every migration applied, every control bundle uploaded, every pod ready,
#      the signing key readable by the server's user only.
#   2. `helm upgrade` applies a migration that the new image adds, and a
#      sign-in token from before the upgrade still works.
#   3. an autoscaler above one replica is refused without a signing-key Secret.
#   4. with the Secret and two replicas, a token from one pod is accepted by
#      the other.
#
# The chart's images are built from this checkout, so the test is of this
# commit and not of a published release.
#
# Needs docker, kind, kubectl, helm, openssl, curl and jq. It creates one kind
# cluster with its own kubeconfig and deletes only that cluster.
#
#   SKIP_BUILD=1   the three images already exist locally under the chart's names
#   KEEP=1         leave the cluster up (the script prints how to reach it)
#   KIND=...       the kind binary

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
chart="${CHART:-$root/deploy/helm}"
KIND="${KIND:-kind}"
cluster="atlas-chart-$$"
release=security-atlas
ns=security-atlas
full="$release" # the fullname when the release name contains the chart name

work="$(mktemp -d)"
export KUBECONFIG="$work/kubeconfig"
forwards=()

version="$(sed -n 's/^appVersion: "\([^"]*\)".*/\1/p' "$chart/Chart.yaml")"
registry=ghcr.io/mgoodric/security-atlas

cleanup() {
  status=$?
  for pid in ${forwards[@]+"${forwards[@]}"}; do kill "$pid" 2>/dev/null || true; done
  if [ "$status" -ne 0 ] && [ -s "$KUBECONFIG" ]; then
    echo "--- diagnostics"
    kubectl -n "$ns" get pods,jobs,pvc 2>&1 || true
    kubectl -n "$ns" get events --sort-by=.lastTimestamp 2>&1 | tail -30 || true
    for pod in $(kubectl -n "$ns" get pods -o name 2>/dev/null); do
      echo "--- logs $pod"
      kubectl -n "$ns" logs "$pod" --all-containers --tail=30 2>&1 || true
    done
  fi
  if [ "${KEEP:-}" = 1 ]; then
    echo "cluster $cluster kept: export KUBECONFIG=$KUBECONFIG"
  else
    retry "$KIND" delete cluster --name "$cluster" >/dev/null ||
      echo "cluster $cluster was not deleted" >&2
    rm -rf "$work"
  fi
  exit "$status"
}
trap cleanup EXIT

step() { echo "==> $* (${SECONDS}s)"; }
fail() {
  echo "FAIL $*"
  exit 1
}
expect() { # name got want
  [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"
  echo "ok   $1: $2"
}

# Image pulls fail now and then (Docker Hub rate limits, registry errors).
retry() {
  local n
  for n in 1 2; do
    "$@" && return 0
    echo "attempt $n failed, retrying: $1 $2"
    sleep $((n * ${RETRY_DELAY:-15}))
  done
  "$@"
}

images=("$registry:$version" "$registry-web:$version" "$registry-bootstrap:$version")
if [ "${SKIP_BUILD:-}" != 1 ]; then
  step "building the images"
  retry docker build -q -f "$root/deploy/docker/atlas.Dockerfile" -t "${images[0]}" "$root"
  retry docker build -q -f "$root/deploy/docker/web.Dockerfile" -t "${images[1]}" "$root"
  retry docker build -q -f "$root/deploy/docker/bootstrap.Dockerfile" -t "${images[2]}" "$root"
fi

step "creating kind cluster $cluster"
retry "$KIND" create cluster --name "$cluster" --wait 120s
"$KIND" load docker-image --name "$cluster" "${images[@]}"

step "starting Postgres (the chart bundles none)"
kubectl create namespace "$ns"
kubectl -n "$ns" create configmap pg-roles \
  --from-file=01-roles.sql="$root/migrations/bootstrap/01-roles.sql"
kubectl -n "$ns" apply -f - <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata: {name: postgres}
spec:
  selector: {matchLabels: {app: postgres}}
  template:
    metadata: {labels: {app: postgres}}
    spec:
      containers:
        - name: postgres
          image: postgres:16-alpine
          env:
            - {name: POSTGRES_DB, value: security_atlas}
            - {name: POSTGRES_HOST_AUTH_METHOD, value: trust}
          readinessProbe:
            exec: {command: [pg_isready, -h, 127.0.0.1, -U, postgres]}
            periodSeconds: 2
          volumeMounts:
            - {name: roles, mountPath: /docker-entrypoint-initdb.d}
      volumes:
        - name: roles
          configMap: {name: pg-roles}
---
apiVersion: v1
kind: Service
metadata: {name: postgres}
spec:
  selector: {app: postgres}
  ports: [{port: 5432}]
YAML
kubectl -n "$ns" rollout status deployment/postgres --timeout=180s

# One value of the chart's Secret. Never printed: compare digests.
secret_value() {
  kubectl -n "$ns" get secret "$full-secrets" -o "jsonpath={.data.$1}" | base64 -d
}
generated() {
  local k
  for k in BEARER_HASH_KEY ATLAS_BOOTSTRAP_TOKEN ATLAS_DEFAULT_USER_PASSWORD; do
    secret_value "$k" | cksum
  done
}
sql() {
  kubectl -n "$ns" exec deployment/postgres -- \
    psql -U postgres -d security_atlas -tAc "$1"
}
rollouts() {
  local d
  for d in atlas web minio; do
    kubectl -n "$ns" rollout status "deployment/$full-$d" --timeout=180s
  done
  kubectl -n "$ns" rollout status "statefulset/$full-nats" --timeout=180s
}
migrations() { find "$root/migrations/sql" -name '*.sql' ! -name '*.down.sql' | wc -l | tr -d ' '; }

# forward NAME TARGET REMOTE_PORT: port-forward on a free local port, into $url.
forward() {
  local log="$work/$1.log" port=""
  kubectl -n "$ns" port-forward "$2" ":$3" >"$log" 2>&1 &
  forwards+=("$!")
  for _ in $(seq 1 50); do
    port="$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$log" | head -1)"
    [ -n "$port" ] && break
    sleep 0.2
  done
  [ -n "$port" ] || fail "port-forward to $2: $(cat "$log")"
  url="http://127.0.0.1:$port"
}

sign_in_status() { # url password
  jq -n --arg p "$2" '{email: "admin@example.com", password: $p}' |
    curl -sS -o /dev/null -w '%{http_code}' "$1/auth/local/login" -H 'Content-Type: application/json' --data-binary @-
}
# Sign-in of the default user, with the generated password.
sign_in() {
  secret_value ATLAS_DEFAULT_USER_PASSWORD | jq -Rs '{email: "admin@example.com", password: .}' |
    curl -fsS "$1/auth/local/login" -H 'Content-Type: application/json' --data-binary @- | jq -er .token
}
api_status() { # url token
  curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $2" "$1/v1/controls"
}

step "helm install with the default values"
install_from=$SECONDS
helm install "$release" "$chart" -n "$ns" --wait --timeout 10m
echo "helm install took $((SECONDS - install_from))s"
rollouts
revision_of_atlas() {
  kubectl -n "$ns" get deployment "$full-atlas" \
    -o jsonpath='{.metadata.annotations.deployment\.kubernetes\.io/revision}'
}
expect "atlas Deployment revision after a fresh install" "$(revision_of_atlas)" 1

expect "migrations applied" "$(sql 'SELECT count(*) FROM schema_migrations')" "$(migrations)"
expect "control bundles uploaded" \
  "$(sql "SELECT count(DISTINCT bundle_id) FROM controls WHERE superseded_by IS NULL AND bundle_id NOT LIKE 'legacy_%'")" \
  "$(find "$root/controls/soc2" -name control.yaml | wc -l | tr -d ' ')"
# A failed bootstrap attempt leaves a second client behind on its retry.
expect "bootstrap succeeded at the first attempt" "$(sql 'SELECT count(*) FROM oauth_clients')" 1
expect "signing key files (mode uid)" \
  "$(docker exec "$cluster-control-plane" sh -c \
    'find /var/local-path-provisioner -path "*oauth-keys*" -name "*.key" -exec stat -c "%a %u" {} +')" \
  "600 65532"

forward atlas "deployment/$full-atlas" 8080
token="$(sign_in "$url")"
expect "API with a sign-in token" "$(api_status "$url" "$token")" 200
expect "sign-in with a wrong password" "$(sign_in_status "$url" changeme)" 401
expect "API with a bad token" "$(api_status "$url" "$token.x")" 401
forward web "deployment/$full-web" 3000
expect "web answers" "$(curl -sS -o /dev/null -w '%{http_code}' "$url/login")" 200
expect "web redirects stay relative to the caller" \
  "$(curl -sS -o /dev/null -w '%{redirect_url}' "$url/dashboard" | cut -d/ -f1-3)" "$url"

step "an upgrade of the fresh install with the same values restarts nothing"
helm upgrade "$release" "$chart" -n "$ns" --wait --timeout 10m >/dev/null
rollouts >/dev/null
for d in atlas minio; do
  expect "$d Deployment revision after that upgrade" \
    "$(kubectl -n "$ns" get deployment "$full-$d" -o jsonpath='{.metadata.annotations.deployment\.kubernetes\.io/revision}')" 1
done

step "helm upgrade with a new migration"
before="$(generated)"
mkdir "$work/next"
echo 'CREATE TABLE kind_upgrade_probe (id int);' >"$work/next/99999999999999_kind_probe.sql"
printf 'FROM %s\nCOPY 99999999999999_kind_probe.sql /repo/migrations/sql/\n' "${images[2]}" >"$work/next/Dockerfile"
docker build -q -t "$registry-bootstrap:kind-next" "$work/next"
docker tag "${images[0]}" "$registry:kind-next"
docker tag "${images[1]}" "$registry-web:kind-next"
"$KIND" load docker-image --name "$cluster" \
  "$registry:kind-next" "$registry-web:kind-next" "$registry-bootstrap:kind-next"
helm upgrade "$release" "$chart" -n "$ns" --wait --timeout 10m --set image.tag=kind-next
rollouts
expect "new migration recorded" \
  "$(sql "SELECT count(*) FROM schema_migrations WHERE filename = '99999999999999_kind_probe.sql'")" 1
expect "new table exists" "$(sql "SELECT to_regclass('public.kind_upgrade_probe')")" kind_upgrade_probe
forward atlas2 "deployment/$full-atlas" 8080
expect "generated credentials kept by the upgrade" \
  "$([ "$(generated)" = "$before" ] && echo yes)" yes
expect "sign-in after the upgrade" "$([ -n "$(sign_in "$url")" ] && echo yes)" yes

step "an install that holds the old placeholder is refused"
password="$(secret_value ATLAS_DEFAULT_USER_PASSWORD)"
set_password() { # value
  jq -n --arg p "$1" '{stringData: {ATLAS_DEFAULT_USER_PASSWORD: $p}}' |
    kubectl -n "$ns" patch secret "$full-secrets" --type merge --patch-file /dev/stdin >/dev/null
}
revision() { helm status "$release" -n "$ns" -o json | jq .version; }
set_password changeme
rev="$(revision)"
if helm upgrade "$release" "$chart" -n "$ns" --set image.tag=kind-next >"$work/refused.log" 2>&1; then
  fail "upgrade with the placeholder in the Secret was accepted"
fi
grep 'secrets.defaultUserPassword is the published placeholder' "$work/refused.log" >/dev/null ||
  fail "unexpected refusal: $(cat "$work/refused.log")"
expect "refused upgrade leaves the release alone" "$(revision)" "$rev"
set_password "$password"
expect "token from before the upgrade" "$(api_status "$url" "$token")" 200

step "the bootstrap token can be turned off, and stays off"
# API keys, the bootstrap token among them, are accepted over gRPC only.
(cd "$root" && go build -o "$work/atlas-cli" ./cmd/atlas-cli)
old_token="$(secret_value ATLAS_BOOTSTRAP_TOKEN)"
# Asks the running server whether it accepts the token from before.
old_token_answer() {
  local out
  if out="$(SECURITY_ATLAS_TOKEN="$old_token" "$work/atlas-cli" credentials list \
    --endpoint "${url#http://}" --insecure 2>&1)"; then
    echo accepted
  elif grep -i 'unauthenticated' <<<"$out" >/dev/null; then
    echo refused
  else
    echo "$out"
  fi
}
upgrade() { # values...
  helm upgrade "$release" "$chart" -n "$ns" --wait --timeout 10m --set image.tag=kind-next "$@" >/dev/null
  rollouts >/dev/null
}
upgrade
revision="$(revision_of_atlas)"
upgrade
expect "an upgrade with the same values does not restart atlas" "$(revision_of_atlas)" "$revision"
forward grpc "service/$full-atlas" 50051
expect "old bootstrap token before" "$(old_token_answer)" accepted
upgrade --set secrets.bootstrapToken=none
forward grpc2 "service/$full-atlas" 50051
expect "old bootstrap token after none" "$(old_token_answer)" refused
upgrade
expect "bootstrap token length on a later upgrade" "$(secret_value ATLAS_BOOTSTRAP_TOKEN | wc -c | tr -d ' ')" 0

step "a new MinIO password restarts MinIO and atlas together"
minio_revision() {
  kubectl -n "$ns" get deployment "$full-minio" \
    -o jsonpath='{.metadata.annotations.deployment\.kubernetes\.io/revision}'
}
before_minio="$(minio_revision)"
upgrade --timeout 4m --set secrets.minioRootPassword=kind-changed-password
expect "MinIO restarted" "$(($(minio_revision) - before_minio))" 1
upgrade --timeout 4m
expect "atlas and MinIO run after changing back" "$(($(minio_revision) - before_minio))" 2

step "an autoscaler counts as several replicas"
kubectl -n "$ns" autoscale deployment "$full-atlas" --min=1 --max=2
if out="$(helm upgrade "$release" "$chart" -n "$ns" --set image.tag=kind-next 2>&1)"; then
  fail "upgrade with a 1-2 autoscaler and no key Secret was accepted"
fi
grep -q 'oauth.signingKey.existingSecret' <<<"$out" || fail "refusal does not say what to set: $out"
echo "ok   autoscaler refused"
kubectl -n "$ns" delete hpa "$full-atlas"

step "two replicas with a shared key"
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -pkeyopt ec_param_enc:named_curve -out "$work/signing.pem"
kubectl -n "$ns" create secret generic atlas-signing-key \
  --from-file="$(date -u +%Y%m%dT%H%M%SZ).key=$work/signing.pem"
helm upgrade "$release" "$chart" -n "$ns" --wait --timeout 10m --set image.tag=kind-next \
  --set atlas.replicaCount=2 --set oauth.signingKey.existingSecret=atlas-signing-key
rollouts
pods=()
while read -r pod; do pods+=("$pod"); done < <(kubectl -n "$ns" get pods \
  -l app.kubernetes.io/component=atlas --field-selector=status.phase=Running -o json |
  jq -r '.items[] | select(.metadata.deletionTimestamp == null) | "pod/" + .metadata.name')
expect "atlas pods" "${#pods[@]}" 2
forward pod-a "${pods[0]}" 8080
a="$url"
forward pod-b "${pods[1]}" 8080
b="$url"
expect "pod A's token on pod B" "$(api_status "$b" "$(sign_in "$a")")" 200
expect "pod B's token on pod A" "$(api_status "$a" "$(sign_in "$b")")" 200

step "a backup on a volume is taken and restore-checked as atlas_migrate"
expect "atlas_migrate is not a superuser" \
  "$(sql "SELECT count(*) FROM pg_roles WHERE rolname = 'atlas_migrate' AND NOT rolsuper")" 1
kubectl -n "$ns" apply -f - <<'YAML'
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: atlas-backups}
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 1Gi}}
YAML
helm upgrade "$release" "$chart" -n "$ns" --wait --timeout 10m --set image.tag=kind-next \
  --set atlas.backup.existingClaim=atlas-backups \
  --set 'atlas.extraEnv[0].name=ATLAS_BACKUP_ENABLED' \
  --set-string 'atlas.extraEnv[0].value=true'
rollouts >/dev/null
verify=""
for _ in $(seq 1 90); do
  verify="$(sql "SELECT outcome || ': ' || coalesce(detail, '') FROM backup_runs WHERE kind = 'verify' AND outcome <> 'running' ORDER BY started_at DESC LIMIT 1")"
  [ -n "$verify" ] && break
  sleep 2
done
expect "restore check" "${verify%%:*}" succeeded
expect "backup artifacts on the volume" \
  "$(docker exec "$cluster-control-plane" sh -c \
    'find /var/local-path-provisioner -path "*atlas-backups*" -name "*.sql" | wc -l' | tr -d ' ')" 1

step "passed"
