-- security-atlas -- #3223: exchange a personal API key for a short-lived
-- access token.
--
-- 1. api_keys.purpose gains 'api-access': a key a person issued for
--    themselves. Its only use is POST /oauth/token.
-- 2. api_key_access_tokens records which key each exchanged token came from.
-- 3. A trigger revokes a key's unexpired tokens (oauth_revoked_tokens, by
--    jti) in the statement that revokes or deletes the key, so every
--    revocation path (self, admin, gRPC, deactivation, purge) does it in the
--    same transaction without its own code.
-- 4. me_audit_log gains the 'api_key_exchange' action. The CHECK is rewritten
--    in full from 20261323000000_local_invites.sql.

ALTER TABLE api_keys DROP CONSTRAINT IF EXISTS api_keys_purpose_chk;

ALTER TABLE api_keys ADD CONSTRAINT api_keys_purpose_chk
    CHECK (purpose IS NULL OR purpose IN ('bootstrap-recovery', 'policy-sync', 'api-access'));

COMMENT ON COLUMN api_keys.purpose IS
    'Why the key exists, when it is not an ordinary issued key. '
    '''bootstrap-recovery'' marks the admin key reset-bootstrap minted (#1892). '
    '''policy-sync'' marks a key that may only sync policies (#2849). '
    '''api-access'' marks a personal key that may only be exchanged for an access token (#3223).';

CREATE TABLE api_key_access_tokens (
    jti        TEXT PRIMARY KEY,
    tenant_id  UUID NOT NULL,
    api_key_id UUID NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,

    CONSTRAINT api_key_access_tokens_jti_nonempty CHECK (jti <> '')
);

CREATE INDEX idx_api_key_access_tokens_key
    ON api_key_access_tokens (api_key_id, expires_at);

ALTER TABLE api_key_access_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE api_key_access_tokens FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_read ON api_key_access_tokens
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON api_key_access_tokens
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_delete ON api_key_access_tokens
    FOR DELETE USING (current_tenant_matches(tenant_id));

GRANT SELECT, INSERT, DELETE ON api_key_access_tokens TO atlas_app;

CREATE OR REPLACE FUNCTION revoke_api_key_access_tokens()
RETURNS TRIGGER AS $$
BEGIN
    WITH revoked AS (
        INSERT INTO oauth_revoked_tokens (jti, revoked_at, expires_at, revoked_by)
        SELECT jti, now(), expires_at, 'api_key:' || OLD.id
          FROM api_key_access_tokens
         WHERE api_key_id = OLD.id AND expires_at > now()
        ON CONFLICT (jti) DO NOTHING
        RETURNING jti
    )
    INSERT INTO oauth_revocation_events (jti, revoked_at, revoked_by)
    SELECT jti, now(), 'api_key:' || OLD.id FROM revoked;

    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER api_keys_revoke_access_tokens_trg
    BEFORE UPDATE OF revoked_at ON api_keys
    FOR EACH ROW
    WHEN (OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL)
    EXECUTE FUNCTION revoke_api_key_access_tokens();

-- BEFORE, so it reads api_key_access_tokens ahead of the cascade.
CREATE TRIGGER api_keys_delete_access_tokens_trg
    BEFORE DELETE ON api_keys
    FOR EACH ROW
    EXECUTE FUNCTION revoke_api_key_access_tokens();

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
        'api_key_exchange'
    ));
