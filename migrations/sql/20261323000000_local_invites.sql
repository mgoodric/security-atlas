-- security-atlas -- #3225: invite a person with a link and a local password.
--
--   1. local_invites                  one row per invite. Only the keyed HMAC of
--      the link's 256-bit secret is stored (bearer.Hasher); the secret is returned once,
--      by create and reissue. Reissue replaces the hash on the same row, so the
--      old link stops working.
--   2. tenants.local_invites_enabled  an organisation that requires SSO turns
--      invites off; that also stops links already sent. Default on.
--   3. me_audit_log gains the four invite actions and the setting change. The
--      CHECK is rewritten in full from the latest definition
--      (20261272000001_sso_config_delete_audit.sql): every existing value is
--      kept and the new ones are appended.
--
-- ADR-0029. Reversible via 20261323000000_local_invites.down.sql.

CREATE TABLE local_invites (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        UUID NOT NULL,
    email            TEXT NOT NULL,
    display_name     TEXT NOT NULL,
    role             TEXT NOT NULL,
    token_hash       BYTEA NOT NULL,
    expires_at       TIMESTAMPTZ NOT NULL,
    created_by       UUID NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    accepted_at      TIMESTAMPTZ NULL,
    accepted_user_id UUID NULL,
    cancelled_at     TIMESTAMPTZ NULL,
    CONSTRAINT local_invites_token_hash_len CHECK (octet_length(token_hash) = 32),
    CONSTRAINT local_invites_one_outcome CHECK (accepted_at IS NULL OR cancelled_at IS NULL)
);

-- At most one open invite per email in a tenant.
CREATE UNIQUE INDEX local_invites_one_open_per_email
    ON local_invites (tenant_id, lower(email))
    WHERE accepted_at IS NULL AND cancelled_at IS NULL;

ALTER TABLE local_invites ENABLE ROW LEVEL SECURITY;
ALTER TABLE local_invites FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_read ON local_invites
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON local_invites
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_update ON local_invites
    FOR UPDATE USING (current_tenant_matches(tenant_id))
               WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_delete ON local_invites
    FOR DELETE USING (current_tenant_matches(tenant_id));

GRANT SELECT, INSERT, UPDATE, DELETE ON local_invites TO atlas_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON local_invites TO atlas_migrate;

ALTER TABLE tenants
    ADD COLUMN IF NOT EXISTS local_invites_enabled BOOLEAN NOT NULL DEFAULT true;

COMMENT ON COLUMN tenants.local_invites_enabled IS
    '#3225: when false, no local invite can be created, reissued or accepted. For organisations that require SSO. Admin-only; changes are written to me_audit_log.';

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
