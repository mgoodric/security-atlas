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

# The server must refuse a real database login that is not atlas_app (#3308).
refuses_superuser() {
  local id state="" out
  id="$(compose run -d --no-deps \
    -e "DATABASE_URL_APP=postgres://postgres:$POSTGRES_PASSWORD@postgres:5432/security_atlas?sslmode=disable" \
    atlas)"
  for _ in $(seq 30); do
    state="$(docker inspect -f '{{.State.Status}} {{.State.ExitCode}}' "$id")"
    case "$state" in exited*) break ;; esac
    sleep 2
  done
  out="$(docker logs "$id" 2>&1)"
  docker rm -f "$id" >/dev/null
  case "$state" in
    "exited 0" | running* | created* | "")
      echo "watchtower example: server did not exit non-zero as postgres ($state)" >&2
      return 1
      ;;
  esac
  if ! grep -F 'must connect as the atlas_app role' <<<"$out"; then
    echo "watchtower example: refusal message missing" >&2
    echo "$out" >&2
    return 1
  fi
  echo "watchtower example: refused the postgres user ($state)"
}

docker build -q -f deploy/docker/atlas.Dockerfile -t "ghcr.io/mgoodric/security-atlas:$ATLAS_VERSION" .
docker build -q -f deploy/docker/bootstrap.Dockerfile -t "ghcr.io/mgoodric/security-atlas-bootstrap:$ATLAS_VERSION" .

compose up -d atlas

for _ in $(seq 60); do
  if curl -fsS "http://127.0.0.1:$ATLAS_PORT/ready" 2>/dev/null; then
    echo
    echo "watchtower example: started from empty volumes"
    refuses_superuser
    exit 0
  fi
  sleep 2
done
echo "watchtower example: the server did not become ready" >&2
exit 1
