-- The session an authorization code was issued to, as a SHA-256 of its ID:
-- the ID is the cookie value and this table has no row-level security.
ALTER TABLE oauth_auth_codes ADD COLUMN session_ref TEXT NOT NULL DEFAULT '';
