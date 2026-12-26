-- security-atlas#3512: every organization has its record.
--
-- A `tenants` row is added for every tenant id that has users and has none.
-- Existing rows are not changed, and running this again adds nothing.
--
-- The name is a placeholder an admin can rename; it carries the id so it is
-- unique. is_bootstrap_tenant stays at its default (false): at most one row
-- may carry it, and seed.sql and first-install bootstrap set it.
--
-- Runs as the migration role, which has BYPASSRLS, so it sees every tenant.

INSERT INTO tenants (id, name)
SELECT DISTINCT tenant_id, 'Organization ' || tenant_id::text
FROM users
ON CONFLICT (id) DO NOTHING;
