-- Reverses 20261342000000_local_invite_ended.sql. An ended invite is
-- cancelled, so dropping the column cannot bring its link back.

DROP TRIGGER IF EXISTS users_lock_email_on_change ON users;
DROP TRIGGER IF EXISTS users_lock_email_on_insert ON users;
DROP FUNCTION IF EXISTS users_lock_email();
DROP FUNCTION IF EXISTS lock_user_email(UUID, TEXT);
DROP TRIGGER IF EXISTS users_delete_end_local_invites ON users;
DROP TRIGGER IF EXISTS users_end_local_invites ON users;
DROP TRIGGER IF EXISTS user_roles_end_local_invites ON user_roles;
DROP FUNCTION IF EXISTS end_local_invites_of_non_admin();

UPDATE local_invites SET cancelled_at = ended_at
 WHERE ended_at IS NOT NULL AND accepted_at IS NULL AND cancelled_at IS NULL;

ALTER TABLE local_invites DROP COLUMN IF EXISTS ended_at;
