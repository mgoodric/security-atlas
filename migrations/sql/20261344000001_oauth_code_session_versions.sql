-- security-atlas#3285: the session version an authorization code or a device
-- approval was made at (see 20261344000000). Separate from that file because
-- sqlc.yaml does not read the OAuth tables.

ALTER TABLE oauth_auth_codes
    ADD COLUMN session_version BIGINT NOT NULL DEFAULT 0;

ALTER TABLE oauth_device_codes
    ADD COLUMN approved_session_version BIGINT NOT NULL DEFAULT 0;
