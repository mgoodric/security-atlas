-- security-atlas -- #3262: an invite ends for good when its sender stops
-- being an active admin. ADR-0029.
--
--   1. local_invites.ended_at. Set once; only a reissue (a new link from a
--      current admin) clears it. The row stays open, so the pending list
--      shows it and another admin can reissue or cancel it.
--   2. Deferred triggers on user_roles and users set it. Deferred, so a role
--      replacement that removes and re-adds admin in one transaction ends
--      nothing; triggers, so every writer is covered (admin API, SCIM, group
--      mappings, operator SQL).
--   3. A per-address advisory lock on users inserts and address changes.
--      Invite accept takes the same lock before it looks for an account, so
--      an uncommitted SSO or SCIM insert in another letter case is waited for.
--
-- Reversible via 20261342000000_local_invite_ended.down.sql.

ALTER TABLE local_invites ADD COLUMN ended_at TIMESTAMPTZ NULL;

COMMENT ON COLUMN local_invites.ended_at IS
    '#3262: when the sender stopped being an active admin. The link never works again; a reissue clears it.';

-- Open invites whose sender has already lost the standing.
UPDATE local_invites i SET ended_at = now()
 WHERE i.accepted_at IS NULL AND i.cancelled_at IS NULL
   AND NOT EXISTS (
       SELECT 1 FROM users u
         JOIN user_roles ur ON ur.tenant_id = u.tenant_id AND ur.user_id = u.id::text
        WHERE u.tenant_id = i.tenant_id AND u.id = i.created_by
          AND u.status = 'active' AND u.active AND ur.role = 'admin');

CREATE FUNCTION end_local_invites_of_non_admin() RETURNS trigger
    LANGUAGE plpgsql AS $$
DECLARE
    sender TEXT;
BEGIN
    IF TG_TABLE_NAME = 'users' THEN
        sender := OLD.id::text;
    ELSE
        sender := OLD.user_id;
    END IF;
    UPDATE local_invites i SET ended_at = now()
     WHERE i.tenant_id = OLD.tenant_id AND i.created_by::text = sender
       AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.ended_at IS NULL
       AND NOT EXISTS (
           SELECT 1 FROM users u
             JOIN user_roles ur ON ur.tenant_id = u.tenant_id AND ur.user_id = u.id::text
            WHERE u.tenant_id = i.tenant_id AND u.id = i.created_by
              AND u.status = 'active' AND u.active AND ur.role = 'admin');
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER user_roles_end_local_invites
    AFTER DELETE OR UPDATE ON user_roles
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW WHEN (OLD.role = 'admin')
    EXECUTE FUNCTION end_local_invites_of_non_admin();

CREATE CONSTRAINT TRIGGER users_end_local_invites
    AFTER UPDATE OF status, active ON users
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW WHEN (OLD.status = 'active' AND OLD.active
                       AND NOT (NEW.status = 'active' AND NEW.active))
    EXECUTE FUNCTION end_local_invites_of_non_admin();

-- A hard delete takes the standing too. A DELETE trigger's condition cannot
-- name NEW, so it is its own trigger.
CREATE CONSTRAINT TRIGGER users_delete_end_local_invites
    AFTER DELETE ON users
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW
    EXECUTE FUNCTION end_local_invites_of_non_admin();

CREATE FUNCTION lock_user_email(tenant UUID, email TEXT) RETURNS void
    LANGUAGE sql AS $$
    -- Namespace 18 is advisorylock.UserEmail.
    SELECT pg_advisory_xact_lock(18, hashtext(tenant::text || ':' || lower(email)));
$$;

CREATE FUNCTION users_lock_email() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    PERFORM lock_user_email(NEW.tenant_id, NEW.email);
    RETURN NEW;
END $$;

CREATE TRIGGER users_lock_email_on_insert
    BEFORE INSERT ON users
    FOR EACH ROW EXECUTE FUNCTION users_lock_email();

CREATE TRIGGER users_lock_email_on_change
    BEFORE UPDATE OF email ON users
    FOR EACH ROW WHEN (lower(OLD.email) IS DISTINCT FROM lower(NEW.email))
    EXECUTE FUNCTION users_lock_email();
