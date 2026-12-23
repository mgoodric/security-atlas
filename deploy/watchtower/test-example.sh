#!/usr/bin/env bash
# Starts deploy/watchtower/docker-compose.example.yml from empty volumes, with
# images built from this checkout, and waits for the server (#3308). Watchtower
# itself is not started.
set -euo pipefail

cd "$(dirname "$0")/../.."

export ATLAS_VERSION="example-test"
export ATLAS_PORT="${ATLAS_PORT:-18080}"
POSTGRES_PASSWORD="$(openssl rand -hex 16)"
ATLAS_MIGRATE_PASSWORD="$(openssl rand -hex 16)"
ATLAS_APP_PASSWORD="$(openssl rand -hex 16)"
BEARER_HASH_KEY="$(openssl rand -hex 32)"
export POSTGRES_PASSWORD ATLAS_MIGRATE_PASSWORD ATLAS_APP_PASSWORD BEARER_HASH_KEY

# The example names its containers, so copy it without the names: this test
# must not collide with, or touch, a running install on the same host.
work="$(mktemp -d)"
sed '/container_name:/d' deploy/watchtower/docker-compose.example.yml >"$work/compose.yml"
compose() { docker compose -p sa-watchtower-example -f "$work/compose.yml" "$@"; }

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then compose logs --tail=80 || true; fi
  compose down -v >/dev/null 2>&1 || true
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT

docker build -q -f deploy/docker/atlas.Dockerfile -t "ghcr.io/mgoodric/security-atlas:$ATLAS_VERSION" .
docker build -q -f deploy/docker/bootstrap.Dockerfile -t "ghcr.io/mgoodric/security-atlas-bootstrap:$ATLAS_VERSION" .

compose up -d atlas

for _ in $(seq 60); do
  if curl -fsS "http://127.0.0.1:$ATLAS_PORT/ready" 2>/dev/null; then
    echo
    echo "watchtower example: started from empty volumes"
    exit 0
  fi
  sleep 2
done
echo "watchtower example: the server did not become ready" >&2
exit 1
