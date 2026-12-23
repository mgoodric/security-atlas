ALTER TABLE oauth_device_codes DROP COLUMN IF EXISTS approved_session_version;
ALTER TABLE oauth_auth_codes DROP COLUMN IF EXISTS session_version;
