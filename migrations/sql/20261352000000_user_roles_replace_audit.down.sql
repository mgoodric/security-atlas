-- Restores the list 20261340000000 defined.
-- Refuses to drop the role replacements' audit rows.

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM me_audit_log
               WHERE action = 'user_roles_replace') THEN
        RAISE EXCEPTION 'role replacement audit rows exist; refusing to drop audit evidence';
    END IF;
END $$;

ALTER TABLE me_audit_log
    DROP CONSTRAINT IF EXISTS me_audit_log_action_check;

ALTER TABLE me_audit_log
    ADD CONSTRAINT me_audit_log_action_check
    CHECK (action IN (
        'profile.update',
        'preferences.update',
        'session.revoke',
        'audit_log_query_unified',
        'audit_log_export',
        'audit_periods_export',
        'vendors_export',
        'risk_export',
        'controls_export',
        'controls_history_export',
        'evidence_export',
        'policies_export',
        'exceptions_export',
        'samples_export',
        'anchors_export',
        'dashboard_export',
        'tenant_rename',
        'bootstrap_first_install',
        'super_admin_grant',
        'super_admin_revoke',
        'tenant_create',
        'demo_seed_apply',
        'demo_seed_teardown',
        'demo_seed',
        'demo_teardown',
        'authz_bundle_reload',
        'user_tenant_assign',
        'user_tenant_revoke',
        'tenant_gate_policy_update',
        'oidc_identity_link',
        'tenant_risk_review_cadence_update',
        'tenant_self_approval_update',
        'tenant_vendor_initial_review_update',
        'tenant_llm_routing_update',
        'tenant_llm_routing_clear',
        'control_import_settings_update',
        'vendor_owner_update',
        'tenant_sso_config_update',
        'scim_credential_issue',
        'scim_credential_revoke',
        'group_role_mapping_create',
        'group_role_mapping_delete',
        'api_key_issue',
        'api_key_rotate',
        'api_key_revoke',
        'metric_target_set',
        'tenant_sso_config_delete',
        'local_invite_create',
        'local_invite_reissue',
        'local_invite_cancel',
        'local_invite_accept',
        'tenant_local_invites_update',
        'api_key_exchange',
        'mcp_proposal_withdraw',
        'local_password_change',
        'local_password_reset_issue',
        'local_password_reset_accept',
        'local_password_reset_operator',
        'mcp_proposal_approve',
        'mcp_proposal_reject'
    ));
