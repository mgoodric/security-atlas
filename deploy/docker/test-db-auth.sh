# shellcheck shell=bash
# security-atlas#3505 — sourced by the bundle tests.
#
# check_db_auth POSTGRES_CONTAINER ENV_FILE — from a second container on the
# Postgres container's network, every role is refused with no password and
# with a wrong one, and accepted with the one in ENV_FILE. A check from inside
# the Postgres container would prove nothing: the image trusts loopback there.
# Needs fail() from the caller. Passwords travel in the environment only.

db_env() { sed -n "s/^$2=//p" "$1" | tail -1; }

check_db_auth() {
    local cid="$1" env_file="$2" net role name out wrong
    net="$(docker inspect -f '{{range $k, $_ := .NetworkSettings.Networks}}{{$k}} {{end}}' "${cid}" | awk '{print $1}')"
    wrong="$(openssl rand -hex 32)"
    # The Compose service name: `postgres`, or `postgres-edge`.
    local host
    host="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}}' "${cid}")"
    from_outside() { # ROLE — PGPASSWORD is taken from this shell, if exported
        docker run --rm -e PGPASSWORD --network "${net}" postgres:16-alpine \
            psql -X -w -h "${host}" -U "$1" -d security_atlas -tAc 'SELECT 1' 2>&1
    }
    for role in postgres:POSTGRES_PASSWORD atlas_migrate:ATLAS_MIGRATE_PASSWORD atlas_app:ATLAS_APP_PASSWORD; do
        name="${role#*:}"
        role="${role%:*}"
        if out="$(unset PGPASSWORD; from_outside "${role}")"; then
            fail "${role}: a connection with no password was accepted"
        fi
        grep -qF "no password supplied" <<<"${out}" || fail "${role}, no password: unexpected error: ${out}"
        if out="$(PGPASSWORD="${wrong}"; export PGPASSWORD; from_outside "${role}")"; then
            fail "${role}: a wrong password was accepted"
        fi
        grep -qF "password authentication failed" <<<"${out}" || fail "${role}, wrong password: unexpected error: ${out}"
        out="$(PGPASSWORD="$(db_env "${env_file}" "${name}")"; export PGPASSWORD; from_outside "${role}")" \
            || fail "${role}: the right password was refused: ${out}"
        [ "${out}" = "1" ] || fail "${role}: unexpected output with the right password: ${out}"
    done
}
