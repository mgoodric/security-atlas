-- security-atlas -- #3226: change your own local password; admin reset links.
--
--   1. local_password_resets   one row per reset link. Only the keyed HMAC of
--      the link's 256-bit secret is stored (bearer.Hasher).
--   2. user_session_cutoffs    the atlas JWT is stateless, so ending a user's
--      other sessions needs a per-user mark: a token for this user issued at
--      or before not_before is refused, except keep_jti. Not tenant-scoped:
--      like oauth_revoked_tokens it is consulted before any tenant context,
--      and a user id is the only thing it names.
--   3. me_audit_log gains four actions. The CHECK is rewritten in full from
--      20261323000000 plus 'api_key_exchange' from 20261326000000 (#3223)
--      and 'mcp_proposal_withdraw' from 20261332000000 (#3228), which
--      land first, so that neither drops the other's values.
--
-- ADR-0030. Reversible via 20261336000000_local_password_resets.down.sql.

CREATE TABLE local_password_resets (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID NOT NULL,
    user_id      UUID NOT NULL,
    token_hash   BYTEA NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_by   UUID NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    used_at      TIMESTAMPTZ NULL,
    cancelled_at TIMESTAMPTZ NULL,
    CONSTRAINT local_password_resets_token_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT local_password_resets_one_outcome CHECK (used_at IS NULL OR cancelled_at IS NULL)
);

-- At most one open link per user; issuing again closes the previous one.
CREATE UNIQUE INDEX local_password_resets_one_open_per_user
    ON local_password_resets (tenant_id, user_id)
    WHERE used_at IS NULL AND cancelled_at IS NULL;

ALTER TABLE local_password_resets ENABLE ROW LEVEL SECURITY;
ALTER TABLE local_password_resets FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_read ON local_password_resets
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON local_password_resets
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_update ON local_password_resets
    FOR UPDATE USING (current_tenant_matches(tenant_id))
               WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_delete ON local_password_resets
    FOR DELETE USING (current_tenant_matches(tenant_id));

GRANT SELECT, INSERT, UPDATE, DELETE ON local_password_resets TO atlas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON local_password_resets TO atlas_migrate;

CREATE TABLE user_session_cutoffs (
    user_id    UUID PRIMARY KEY,
    not_before TIMESTAMPTZ NOT NULL,
    keep_jti   TEXT NULL
);

GRANT SELECT, INSERT, UPDATE ON user_session_cutoffs TO atlas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON user_session_cutoffs TO atlas_migrate;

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
        'local_password_reset_operator'
    ));
