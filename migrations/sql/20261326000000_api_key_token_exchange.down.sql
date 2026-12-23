-- Reverses 20261326000000_api_key_token_exchange.sql. Refuses to run while
-- personal keys or their audit rows exist: narrowing either CHECK would fail,
-- and dropping the purpose would turn an exchange-only key into a general one.

DO $$
DECLARE n bigint;
BEGIN
    SELECT count(*) INTO n FROM api_keys WHERE purpose = 'api-access';
    IF n > 0 THEN
        RAISE EXCEPTION 'api_keys holds % personal key(s); refusing to narrow the purpose CHECK', n;
    END IF;
    SELECT count(*) INTO n FROM me_audit_log WHERE action = 'api_key_exchange';
    IF n > 0 THEN
        RAISE EXCEPTION 'me_audit_log holds % exchange row(s); refusing to narrow the action CHECK', n;
    END IF;
END $$;

DROP TRIGGER IF EXISTS api_keys_revoke_access_tokens_trg ON api_keys;
DROP TRIGGER IF EXISTS api_keys_delete_access_tokens_trg ON api_keys;
DROP FUNCTION IF EXISTS revoke_api_key_access_tokens();
DROP TABLE IF EXISTS api_key_access_tokens;

ALTER TABLE api_keys DROP CONSTRAINT IF EXISTS api_keys_purpose_chk;
ALTER TABLE api_keys ADD CONSTRAINT api_keys_purpose_chk
    CHECK (purpose IS NULL OR purpose IN ('bootstrap-recovery', 'policy-sync'));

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
        'tenant_local_invites_update'
    ));
