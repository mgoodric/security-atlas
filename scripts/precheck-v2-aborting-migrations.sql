-- security-atlas #3127 pre-check: the four v2.0.0 migrations that abort on
-- legacy data, run BEFORE you upgrade a v1.x database.
--
-- Read-only and counts-only. Every statement runs in a READ ONLY transaction
-- that is rolled back. It prints no id, tenant, name or email. Run it as a
-- role that can see every tenant (the migrate/owner role, which bypasses
-- RLS): under atlas_app the counts see only the current tenant, or none, and
-- read zero without saying so. The first result row reports whether your
-- role qualifies.
--
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/precheck-v2-aborting-migrations.sql
--
-- Every `n` below must be 0. Each query is the migration's own pre-check
-- (the DO block at the top of the named file at tag v2.0.0), so a non-zero
-- count is the condition that makes that migration raise and stop the
-- upgrade. This script repairs nothing; what a cross-tenant or dangling row
-- should become is your call. It targets the schema as it stands at
-- v1.21.0 (the last v1 release); the `risks.category` check cannot run once
-- 20261125000000 has been applied, because that migration drops the column.

BEGIN TRANSACTION READ ONLY;

-- 0. Can this role see every tenant? Must be true, or the counts below are
--    silently partial.
SELECT '0 role sees every tenant (must be true)' AS check_name,
       (rolsuper OR rolbypassrls)::text           AS n
FROM pg_roles
WHERE rolname = current_user;

-- 1. migrations/sql/20260808000000_sample_evidence_tenant_fk.sql:
--    sample rows and annotations that link another tenant's evidence.
SELECT '1 sample_evidence -> other tenant evidence' AS check_name,
       count(*)::text                                AS n
FROM sample_evidence se
JOIN evidence_records er ON er.id = se.evidence_record_id
WHERE er.tenant_id <> se.tenant_id
UNION ALL
SELECT '1 sample_annotations -> other tenant evidence',
       count(*)::text
FROM sample_annotations sa
JOIN evidence_records er ON er.id = sa.evidence_record_id
WHERE er.tenant_id <> sa.tenant_id;

-- 2. migrations/sql/20261271000000_group_mapping_idp_config_fk.sql:
--    group-role mappings naming an IdP config that does not exist, or one
--    that belongs to another tenant. A NULL idp_config_id is allowed.
SELECT '2 group mappings: idp_config_id does not exist' AS check_name,
       count(*)::text                                    AS n
FROM oidc_idp_group_mappings m
WHERE m.idp_config_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM oidc_idp_configs c WHERE c.id = m.idp_config_id)
UNION ALL
SELECT '2 group mappings: idp_config_id in another tenant',
       count(*)::text
FROM oidc_idp_group_mappings m
JOIN oidc_idp_configs c ON c.id = m.idp_config_id
WHERE c.tenant_id <> m.tenant_id;

-- 3. migrations/sql/20261283000000_user_roles_canonical_user_id.sql:
--    user_roles.user_id values that read as a uuid but are not stored in
--    canonical lowercase hyphenated form. Fix per
--    docs/runbooks/user-roles-canonical-user-id.md.
SELECT '3 user_roles.user_id non-canonical uuid' AS check_name,
       count(*)::text                             AS n
FROM user_roles
WHERE regexp_replace(regexp_replace(lower(user_id), '^(urn:uuid:)?\{?', ''), '\}$', '')
          ~ '^(-*[0-9a-f]-*){32}$'
  AND user_id !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';

-- 4. migrations/sql/20261125000000_drop_risk_category_enum.sql:
--    risks whose category_id is NULL, points at no category, or points at a
--    category whose slug is not the risk's enum category. The migration also
--    refuses to run unless its role is a superuser or BYPASSRLS (check 0).
SELECT '4 risks: category_id disagrees with category' AS check_name,
       count(*)::text                                 AS n
FROM risks r
LEFT JOIN org_risk_categories c
       ON c.tenant_id = r.tenant_id AND c.id = r.category_id
WHERE r.category_id IS NULL
   OR c.id IS NULL
   OR c.slug <> r.category::text;

ROLLBACK;
