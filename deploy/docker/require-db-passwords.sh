#!/usr/bin/env bash
# security-atlas — require passwords on an existing bundled Postgres volume
# (security-atlas#3505). Run from the repo root, with the same arguments you
# give `docker compose`:
#
#   bash deploy/docker/require-db-passwords.sh \
#     -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env
#
# It reads .env as compose does and hands what db-passwords.sh needs to that
# one run. Values travel in the environment, never on a command line.
set -euo pipefail

die() {
    echo "atlas-passwords: $*" >&2
    exit 1
}

[ $# -gt 0 ] || die "give the arguments you give docker compose, such as: -f deploy/docker/docker-compose.yml --env-file deploy/docker/.env"
compose=(docker compose "$@")

services="$("${compose[@]}" config --services)" || die "docker compose could not read the files. Nothing was changed."
service=postgres
suffix=
if grep -qx postgres-edge <<<"${services}"; then
    service=postgres-edge
    suffix=_EDGE
fi

environment="$("${compose[@]}" config --environment)" ||
    die "this docker compose has no 'config --environment'; update Docker Compose. Nothing was changed."
value() { sed -n "s/^$1=//p" <<<"${environment}" | tail -1; }

# The running container's copy is as old as its start, so .env's goes in too.
POSTGRES_PASSWORD="$(value POSTGRES_PASSWORD)"
export POSTGRES_PASSWORD
run=("${compose[@]}" exec -T -u postgres -e POSTGRES_PASSWORD)
script=(sh /docker-entrypoint-initdb.d/02-atlas-passwords.sh upgrade)

# The host DATABASE_URL_MIGRATE names; another one means an external Postgres.
# Anything that does not read cleanly takes the bundled path, which checks the
# whole URL before it changes anything.
url="$(value "DATABASE_URL_MIGRATE${suffix}")"
host=
case ${url} in
    postgres://* | postgresql://*)
        host="${url#*://}"
        host="${host#*@}"
        # A second @ means the password holds one, and the host is not known.
        case ${host%%\?*} in
            *@*) die "an @ in the password of DATABASE_URL_MIGRATE${suffix} must be written %40. Nothing was changed." ;;
        esac
        case ${host} in
            \[*) host="${host%%]*}]" ;;
            *) host="${host%%[/:?]*}" ;;
        esac
        ;;
esac
if [ -n "${host}" ] && [ "${host}" != "${service}" ]; then
    echo "atlas-passwords: DATABASE_URL_MIGRATE${suffix} names another server; only the bundled Postgres's own superuser password is set (if this is the bundled database, use the host name ${service})"
    exec "${run[@]}" "${service}" "${script[@]}" external
fi

ATLAS_APP_PASSWORD="$(value ATLAS_APP_PASSWORD)"
ATLAS_MIGRATE_PASSWORD="$(value ATLAS_MIGRATE_PASSWORD)"
DATABASE_URL_APP="$(value "DATABASE_URL_APP${suffix}")"
DATABASE_URL_MIGRATE="$(value "DATABASE_URL_MIGRATE${suffix}")"
export ATLAS_APP_PASSWORD ATLAS_MIGRATE_PASSWORD DATABASE_URL_APP DATABASE_URL_MIGRATE
exec "${run[@]}" -e ATLAS_APP_PASSWORD -e ATLAS_MIGRATE_PASSWORD \
    -e DATABASE_URL_APP -e DATABASE_URL_MIGRATE "${service}" "${script[@]}"
