-- security-atlas#3512: every organization has its record.
--
-- A `tenants` row is added for every tenant id that has users, an SSO config
-- or a SCIM credential that is not revoked, and has none. The all-zeros id is
-- not an organization. Existing rows are not changed, and running this again
-- adds nothing.
--
-- The name is a placeholder an admin can rename; it carries the id so it is
-- unique. is_bootstrap_tenant stays at its default (false): at most one row
-- may carry it, and seed.sql and first-install bootstrap set it.
--
-- Runs as the migration role, which has BYPASSRLS, so it sees every tenant.

INSERT INTO tenants (id, name)
SELECT tenant_id, 'Organization ' || tenant_id::text
FROM (
    SELECT tenant_id FROM users
    UNION
    SELECT tenant_id FROM oidc_idp_configs
    UNION
    SELECT tenant_id FROM scim_credentials WHERE revoked_at IS NULL
) AS in_use
WHERE tenant_id <> '00000000-0000-0000-0000-000000000000'
ON CONFLICT (id) DO NOTHING;
