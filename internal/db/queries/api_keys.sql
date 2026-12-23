-- name: InsertAPIKey :one
-- Persist a new API key. token_hash is HMAC-SHA256(plaintext, BEARER_HASH_KEY)
-- per ADR 0002 — computed by the application layer before this call. last4 is
-- the last four characters of the plaintext bearer (safe to surface).
INSERT INTO api_keys (
    id, tenant_id, token_hash, scope_predicate, allowed_kinds,
    issued_by, expires_at, rotated_from,
    is_admin, is_approver, owner_roles, last4, ttl_seconds, purpose,
    minted_by, label
)
VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8,
    $9, $10, $11, $12, $13, $14,
    $15, $16
)
RETURNING *;

-- name: GetAPIKeyByHash :one
-- Constant-time lookup by HMAC hash. Returns the row whether revoked, retired,
-- or expired — the caller (credstore.Authenticate) is responsible for the
-- state-check tree.
SELECT *
FROM api_keys
WHERE token_hash = $1;

-- name: GetAPIKeyByID :one
SELECT *
FROM api_keys
WHERE tenant_id = $1 AND id = $2;

-- name: GetAPIKeyByIDForUpdate :one
-- GetAPIKeyByID with a row lock, for the audited revoke paths (#2740): two
-- replicas revoking one key serialize here, so the second sees revoked_at
-- set and writes no second api_key_revoke row.
SELECT *
FROM api_keys
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListAPIKeysByTenant :many
-- Active keys for a tenant. Excludes revoked rows; includes retired-but-not-yet-
-- past-grace predecessors so the admin UI can show "rotating out — valid until X."
SELECT *
FROM api_keys
WHERE tenant_id = $1 AND revoked_at IS NULL
ORDER BY issued_at DESC;

-- name: ListAllActiveAPIKeys :many
-- Scan for the credstore persistence layer (OE-435): every non-revoked key
-- across ALL tenants. A process restart rehydrates the in-memory credstore
-- from it, and recovery-key revocation reads it (#3245). Runs under the
-- BYPASSRLS atlas_migrate pool — the same pre-tenant-context posture as
-- GetAPIKeyByHash (the row's tenant_id is what the credential CARRIES;
-- per-request authorization still happens against it). Expired and
-- past-grace rows are filtered by the caller, which owns the clock.
SELECT *
FROM api_keys
WHERE revoked_at IS NULL
ORDER BY issued_at;

-- name: TouchAPIKeyLastUsed :exec
-- Best-effort timestamp bump. Failure here is logged but never blocks the
-- authenticated request.
UPDATE api_keys
SET last_used_at = now()
WHERE token_hash = $1;

-- name: RevokeAPIKey :exec
UPDATE api_keys
SET revoked_at = now()
WHERE tenant_id = $1 AND id = $2;

-- name: SetAPIKeyRetiresAt :exec
-- Set the predecessor's retirement deadline on rotation. After retires_at the
-- predecessor's bearer no longer authenticates (credstore.Authenticate enforces).
UPDATE api_keys
SET retires_at = $3
WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: RevokeUserAPIKeys :many
-- Deactivation (#1915): revoke every live key owned by the user (issued_by).
-- Keys with no owner (issued_by IS NULL: the env bootstrap key, recovery
-- keys, admin-issued push keys) never match. Returns the revoked ids.
UPDATE api_keys
SET revoked_at = now()
WHERE tenant_id = $1 AND issued_by = $2 AND revoked_at IS NULL
RETURNING id;
