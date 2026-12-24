-- name: CreateSession :one
-- Persist a new session row. The id is generated server-side by the caller as
-- a 32-byte crypto/rand string; we pass it in so the cookie and the row share
-- exact bytes.
--
-- Slice 162: now also accepts user_agent + ip_address. The geo_country /
-- geo_city columns are NOT populated here — they're filled by a future
-- enrichment hook (per slice 162 P0-162-3). The two captured fields are
-- nullable: callers that do not provide them (e.g. background-task token
-- issuance flows that have no http.Request in context) pass NULL.
INSERT INTO sessions (
    id, tenant_id, user_id, idp_issuer, idp_subject, expires_at,
    user_agent, ip_address, session_version, sign_ins
)
VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING *;

-- name: GetSessionByID :one
-- Read a session by cookie id. Returns the row whether revoked or expired;
-- the caller checks `revoked_at IS NULL` and `expires_at > now()`.
SELECT *
FROM sessions
WHERE tenant_id = $1 AND id = $2;

-- name: TouchSession :exec
-- Update last_seen_at and (when given) bump expires_at. Caller computes the
-- new expires_at — sliding-window logic lives in the sessions package.
UPDATE sessions
SET last_seen_at = now(),
    expires_at = $3
WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: RevokeSession :one
-- POST /auth/logout, where the cookie is the proof of ownership. Idempotent, and
-- returns the sign-ins again, as RevokeSessionForUser does.
UPDATE sessions
SET revoked_at = COALESCE(revoked_at, now())
WHERE tenant_id = $1 AND id = $2
RETURNING user_id, sign_ins;

-- name: ListSessionsForUser :many
-- Slice 108: GET /v1/me/sessions. Returns the caller's currently-valid sessions
-- (revoked_at IS NULL AND expires_at > now()). Tenant scoped via RLS + explicit filter.
SELECT *
FROM sessions
WHERE tenant_id = $1
  AND user_id = $2
  AND revoked_at IS NULL
  AND expires_at > now()
ORDER BY last_seen_at DESC;

-- name: RevokeSessionForUser :one
-- Slice 108: DELETE /v1/me/sessions/{id}. Atomic ownership-guard via the WHERE clause:
-- the row is only updated when (tenant_id, id, user_id) all match; no row means
-- "no such session under this user" and the handler returns 404 (not 403) to avoid
-- the existence-oracle on cross-user ids. Idempotent: re-revoking an already-revoked
-- row leaves revoked_at unchanged and returns the sign-ins again, so a revoke that
-- failed to end them can be retried. The row lock makes a mint that is recording a
-- sign-in either land first, and be returned here, or find the row revoked.
UPDATE sessions
SET revoked_at = COALESCE(revoked_at, now())
WHERE tenant_id = $1 AND id = $2 AND user_id = $3
RETURNING sign_ins;

-- name: ListUnexpiredSessionIDsForUser :many
-- The sessions DELETE /v1/me/sessions/{id} may name: revoked ones included, for
-- the retry above.
SELECT id
FROM sessions
WHERE tenant_id = $1
  AND user_id = $2
  AND expires_at > now();

-- name: RevokeOtherSessionsForUser :execrows
-- Slice 108: DELETE /v1/me/sessions (no {id}). Revokes every valid session for the
-- caller EXCEPT the one identified by $3 (the "current" session id). When the caller
-- has no current-session cookie, pass an empty string to revoke ALL sessions for the
-- user — there is no way to keep the request alive past this point anyway.
UPDATE sessions
SET revoked_at = now()
WHERE tenant_id = $1
  AND user_id = $2
  AND id <> $3
  AND revoked_at IS NULL;
