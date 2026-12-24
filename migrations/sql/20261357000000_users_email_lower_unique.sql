-- security-atlas -- #3312: one account per email address in a tenant, whatever
-- the letter case.
--
-- users_email_per_tenant_unique (exact bytes) stays: seed.sql names it in
-- ON CONFLICT. This index is stricter.
--
-- Existing duplicates are the operator's to resolve. This migration changes no
-- account: it stops and names the command that lists them. The error replaces
-- Postgres's own, whose DETAIL would print an address into the migrate log.
--
-- Reversible via 20261357000000_users_email_lower_unique.down.sql.

DO $$
BEGIN
    CREATE UNIQUE INDEX users_email_lower_per_tenant_unique
        ON users (tenant_id, lower(email));
EXCEPTION WHEN unique_violation THEN
    RAISE EXCEPTION 'users: some accounts in one tenant have email addresses that differ only in letter case. No account was changed.'
        USING HINT = 'List them with "atlas-cli users duplicate-emails", resolve them as the upgrade notes say (docs-site/docs/upgrade.md, "Duplicate email addresses"), then run the migration again.';
END $$;
