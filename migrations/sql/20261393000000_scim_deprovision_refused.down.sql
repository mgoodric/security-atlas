-- Reverses 20261393000000_scim_deprovision_refused.sql.
--
-- The restored CHECK fails while any 'user.deprovision_refused' or
-- 'user.address_change_refused' row exists.
-- That is deliberate: scim_audit_log is append-only, and a down migration does
-- not delete audit rows.

DROP FUNCTION IF EXISTS notify_super_admins_deprovision_refused(UUID, UUID);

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
        'tenant_last_admin_deprovisioned'
    ));
