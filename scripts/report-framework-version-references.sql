-- Report stored references to a framework version or framework requirement
-- that belongs to a different organisation than the row holding it. No rows
-- means none are stored in the tables listed below.
--
-- Read-only: one SELECT in a READ ONLY transaction that is rolled back. It
-- prints ids only, never names. Run it as the migration role, which sees every
-- tenant:
--
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/report-framework-version-references.sql
--
-- A role that row-level security applies to would see only part of the data,
-- so row_security is off: such a role gets an error instead of an empty report.
--
-- A shared version or requirement (tenant_id IS NULL) is never reported.
-- framework_posture_targets has no id of its own; its row_id is the version id.
-- Not covered, because these tables have no tenant_id to compare with:
-- scf_anchors, scf_edge_remap_proposals, framework_version_migrations,
-- framework_version_audit, fw_to_scf_edges.

BEGIN TRANSACTION READ ONLY;
SET LOCAL row_security = off;

WITH refs (table_name, column_name, row_id, tenant_id, version_id) AS (
    SELECT 'audit_periods', 'framework_version_id', id, tenant_id, framework_version_id FROM audit_periods
    UNION ALL
    SELECT 'control_import_batches', 'framework_version_id', id, tenant_id, framework_version_id FROM control_import_batches
    UNION ALL
    SELECT 'control_import_batches', 'scf_framework_version_id', id, tenant_id, scf_framework_version_id FROM control_import_batches
    UNION ALL
    SELECT 'csf_assessment_audit', 'framework_version_id', id, tenant_id, framework_version_id FROM csf_assessment_audit
    UNION ALL
    SELECT 'csf_profiles', 'framework_version_id', id, tenant_id, framework_version_id FROM csf_profiles
    UNION ALL
    SELECT 'csf_tier_ratings', 'framework_version_id', id, tenant_id, framework_version_id FROM csf_tier_ratings
    UNION ALL
    SELECT 'framework_import_audit_log', 'framework_version_id', id, tenant_id, framework_version_id FROM framework_import_audit_log
    UNION ALL
    SELECT 'framework_posture_target_audit_log', 'framework_version_id', id, tenant_id, framework_version_id FROM framework_posture_target_audit_log
    UNION ALL
    SELECT 'framework_posture_targets', 'framework_version_id', framework_version_id, tenant_id, framework_version_id FROM framework_posture_targets
    UNION ALL
    SELECT 'framework_requirements', 'framework_version_id', id, tenant_id, framework_version_id FROM framework_requirements
    UNION ALL
    SELECT 'framework_scopes', 'framework_version_id', id, tenant_id, framework_version_id FROM framework_scopes
    UNION ALL
    SELECT 'frameworks', 'latest_version_id', id, tenant_id, latest_version_id FROM frameworks
    UNION ALL
    SELECT 'scf_overlay_remap_proposals', 'target_framework_version_id', id, tenant_id, target_framework_version_id FROM scf_overlay_remap_proposals
    UNION ALL
    SELECT 'scf_remap_proposals', 'target_framework_version_id', id, tenant_id, target_framework_version_id FROM scf_remap_proposals
)
SELECT r.table_name, r.column_name, r.row_id, r.tenant_id, r.version_id AS referenced_id
FROM refs r
JOIN framework_versions v ON v.id = r.version_id
WHERE v.tenant_id IS NOT NULL
  AND v.tenant_id IS DISTINCT FROM r.tenant_id
UNION ALL
SELECT 'csf_profile_selections', 'framework_requirement_id', s.id, s.tenant_id, q.id
FROM csf_profile_selections s
JOIN framework_requirements q ON q.id = s.framework_requirement_id
WHERE q.tenant_id IS NOT NULL
  AND q.tenant_id <> s.tenant_id
UNION ALL
SELECT 'framework_scope_applicability', 'framework_requirement_id', s.id, s.tenant_id, q.id
FROM framework_scope_applicability s
JOIN framework_requirements q ON q.id = s.framework_requirement_id
WHERE q.tenant_id IS NOT NULL
  AND q.tenant_id <> s.tenant_id
UNION ALL
SELECT 'fw_to_scf_overlay_edges', 'framework_requirement_id', s.id, s.tenant_id, q.id
FROM fw_to_scf_overlay_edges s
JOIN framework_requirements q ON q.id = s.framework_requirement_id
WHERE q.tenant_id IS NOT NULL
  AND q.tenant_id <> s.tenant_id
ORDER BY 1, 2, 3;

ROLLBACK;
