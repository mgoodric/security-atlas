-- security-atlas -- #3218 rollback. Restores the schema as of 20261321000000.
--
-- Dropping the column makes every organisation's private requirements readable
-- by every tenant again.

CREATE OR REPLACE VIEW effective_fw_to_scf_edges
WITH (security_invoker = true) AS
SELECT
    e.id,
    e.framework_requirement_id,
    e.scf_anchor_id,
    e.relationship_type,
    e.strength,
    e.source_attribution,
    e.rationale,
    e.created_at,
    e.updated_at,
    e.mapping_tier,
    'catalog'::text AS origin
FROM fw_to_scf_edges e
WHERE e.retired_at IS NULL
UNION ALL
SELECT
    o.id,
    o.framework_requirement_id,
    o.scf_anchor_id,
    o.relationship_type,
    o.strength,
    'org_internal'::crosswalk_source_attribution,
    o.rationale,
    o.created_at,
    o.updated_at,
    'verified'::crosswalk_mapping_tier,
    'overlay'::text
FROM fw_to_scf_overlay_edges o
WHERE o.status = 'active'
  AND current_tenant_matches(o.tenant_id)
  AND NOT EXISTS (
      SELECT 1
      FROM fw_to_scf_edges c
      WHERE c.framework_requirement_id = o.framework_requirement_id
        AND c.scf_anchor_id = o.scf_anchor_id
        AND c.retired_at IS NULL
        AND c.relationship_type <> 'no_relationship'
        AND c.mapping_tier <> 'rejected'
  );

GRANT UPDATE ON frameworks, framework_versions TO atlas_app;

DROP POLICY IF EXISTS own_tenant_delete ON framework_versions;
DROP POLICY IF EXISTS own_tenant_delete ON frameworks;

DROP POLICY IF EXISTS tenant_delete ON framework_requirements;
DROP POLICY IF EXISTS tenant_update ON framework_requirements;
DROP POLICY IF EXISTS tenant_write ON framework_requirements;
DROP POLICY IF EXISTS tenant_read ON framework_requirements;
ALTER TABLE framework_requirements NO FORCE ROW LEVEL SECURITY;
ALTER TABLE framework_requirements DISABLE ROW LEVEL SECURITY;

DROP TRIGGER IF EXISTS framework_versions_guard_requirement_tenant_trg ON framework_versions;
DROP FUNCTION IF EXISTS framework_versions_guard_requirement_tenant();
DROP TRIGGER IF EXISTS framework_requirements_guard_tenant_trg ON framework_requirements;
DROP FUNCTION IF EXISTS framework_requirements_guard_tenant();

ALTER TABLE framework_requirements DROP COLUMN IF EXISTS tenant_id;
