-- security-atlas: record and announce a refused SCIM deactivation, and record
-- a refused SCIM address change.
--
-- SCIM refuses (409) to deactivate the last super_admin who can sign in. The
-- caller is an identity provider, so the refusal is also written to
-- scim_audit_log and sent to the super_admins as an in-app notification, the
-- way the last-tenant-admin alert is (20261242000000, 20261243000000).
--
-- seed.sql no longer names users_email_per_tenant_unique in ON CONFLICT, as
-- the comment in 20261357000000 says it does.

-- ===== 1. scim_audit_log.action CHECK =====

ALTER TABLE scim_audit_log
    DROP CONSTRAINT IF EXISTS scim_audit_log_action_check;

ALTER TABLE scim_audit_log
    ADD CONSTRAINT scim_audit_log_action_check
    CHECK (action IN (
        'user.provision',
        'user.replace',
        'user.patch',
        'user.deprovision',
        'user.reprovision',
        'user.delete',
        'tenant_last_admin_deprovisioned',
        'user.deprovision_refused',
        'user.address_change_refused'
    ));

-- ===== 2. super-admin notification =====

-- SECURITY DEFINER because the rows land in other tenants. To keep the grant
-- to atlas_app safe: the caller can raise it only for its own RLS tenant and a
-- user of that tenant; it writes nothing unless that user is the only
-- super_admin who can sign in; and it skips a recipient who already has an
-- unread notice about the same user.
CREATE OR REPLACE FUNCTION notify_super_admins_deprovision_refused(
    p_tenant UUID,
    p_user UUID
)
RETURNS INTEGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_notified INTEGER;
BEGIN
    IF p_tenant IS NULL OR NOT current_tenant_matches(p_tenant) THEN
        RAISE EXCEPTION 'notify_super_admins_deprovision_refused: tenant is not the current tenant'
            USING ERRCODE = '42501';
    END IF;

    IF p_user IS NULL OR NOT EXISTS (
        SELECT 1 FROM users u WHERE u.id = p_user AND u.tenant_id = p_tenant
    ) THEN
        RAISE EXCEPTION 'notify_super_admins_deprovision_refused: user is not a user of the tenant'
            USING ERRCODE = '22023';
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
         WHERE sa.user_id = p_user AND u.status = 'active' AND u.active
    ) OR EXISTS (
        SELECT 1 FROM super_admins sa JOIN users u ON u.id = sa.user_id
         WHERE sa.user_id <> p_user AND u.status = 'active' AND u.active
    ) THEN
        RETURN 0;
    END IF;

    INSERT INTO notifications (id, tenant_id, recipient_user_id, type, payload)
    SELECT gen_random_uuid(),
           u.tenant_id,
           u.id::text,
           'super_admin.deprovision_refused',
           jsonb_build_object('tenant_id', p_tenant, 'user_id', p_user)
    FROM super_admins sa
    JOIN users u ON u.id = sa.user_id
    WHERE u.status = 'active'
      AND u.active
      AND NOT EXISTS (
          SELECT 1
          FROM notifications n
          WHERE n.tenant_id         = u.tenant_id
            AND n.recipient_user_id = u.id::text
            AND n.type              = 'super_admin.deprovision_refused'
            AND n.read_at IS NULL
            AND n.payload->>'user_id' = p_user::text);

    GET DIAGNOSTICS v_notified = ROW_COUNT;
    RETURN v_notified;
END;
$$;

COMMENT ON FUNCTION notify_super_admins_deprovision_refused(UUID, UUID) IS
    'Notify the super_admins who can sign in that a SCIM deactivation of p_user was refused. Callable only for the caller''s RLS tenant and a user of it; writes nothing unless p_user is the only usable super_admin, and skips a recipient with an unread notice about the same user.';

REVOKE ALL ON FUNCTION notify_super_admins_deprovision_refused(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION notify_super_admins_deprovision_refused(UUID, UUID) TO atlas_app;
