-- End every server-side session once. Audit rows written before this release
-- hold session IDs, which are the atlas_session cookie values, and tenant
-- admins can read them. Audit rows are append-only, so the sessions end
-- instead. Sessions belong to all tenants: the migration role bypasses RLS,
-- and row_security = off makes this fail rather than silently skip rows.
SET row_security = off;

-- A token minted from one of those cookies can be renewed by token exchange,
-- so the same users' tokens are cut off too, by their session version.
WITH ended AS (
    UPDATE sessions SET revoked_at = now()
     WHERE revoked_at IS NULL AND expires_at > now()
    RETURNING user_id
)
INSERT INTO user_session_cutoffs (user_id, version, not_before, keep_jti)
SELECT DISTINCT user_id, 1, now(), NULL FROM ended
ON CONFLICT (user_id) DO UPDATE SET keep_jti = NULL,
    version = user_session_cutoffs.version + 1, not_before = now();

RESET row_security;
