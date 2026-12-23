-- security-atlas -- #3218: requirements of organisation-owned frameworks are
-- visible only to that organisation.
--
-- framework_requirements was catalog-only: no tenant_id, no RLS. frameworks and
-- framework_versions already let a row belong to one tenant; this gives their
-- requirements the same rule. tenant_id NULL = bundled catalog, readable by
-- every tenant.
--
-- Constitutional invariant 6: isolation is enforced by the database.
--
-- Also closes, on the parent tables, two ways atlas_app could change bundled
-- requirements without any grant on framework_requirements: deleting a bundled
-- framework or version cascades to them, and re-tenanting one then made it
-- deletable as the tenant's own.
--
-- Reversible via 20261322000000_framework_requirements_tenant_rls.down.sql.

ALTER TABLE framework_requirements ADD COLUMN IF NOT EXISTS tenant_id UUID NULL;

-- Backfill. The immutability trigger rejects any UPDATE under a non-draft
-- version, so it is off for this one statement. The migrate step applies each
-- file in one transaction, so it is never off for another session's writes.
ALTER TABLE framework_requirements DISABLE TRIGGER trg_framework_requirement_immutability;

UPDATE framework_requirements fr
SET tenant_id = fv.tenant_id
FROM framework_versions fv
WHERE fv.id = fr.framework_version_id
  AND fr.tenant_id IS DISTINCT FROM fv.tenant_id;

ALTER TABLE framework_requirements ENABLE TRIGGER trg_framework_requirement_immutability;

-- ===== a requirement's tenant is its version's tenant =====
--
-- A composite foreign key cannot say this: MATCH SIMPLE skips the check when
-- tenant_id is NULL, so a private requirement could be stored as catalog.
--
-- SECURITY DEFINER with row_security off: the check must see the version
-- whatever the caller's tenant context, and errors rather than passing if the
-- owner ever loses BYPASSRLS. FOR SHARE makes a concurrent re-tenant of the
-- version wait, so the parent-side check below sees this row.

CREATE OR REPLACE FUNCTION framework_requirements_guard_tenant()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
SET row_security = off
AS $$
DECLARE
    owner_tenant UUID;
BEGIN
    SELECT tenant_id INTO owner_tenant
    FROM framework_versions
    WHERE id = NEW.framework_version_id
    FOR SHARE;
    -- A missing version is the FK's error to raise, not this trigger's.
    IF NOT FOUND THEN
        RETURN NEW;
    END IF;
    IF NEW.tenant_id IS DISTINCT FROM owner_tenant THEN
        RAISE EXCEPTION 'framework_requirements: tenant_id must match the tenant of framework version %',
            NEW.framework_version_id
            USING ERRCODE = 'check_violation',
                  CONSTRAINT = 'framework_requirements_tenant_matches_version';
    END IF;
    RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION framework_requirements_guard_tenant() FROM PUBLIC;

DROP TRIGGER IF EXISTS framework_requirements_guard_tenant_trg ON framework_requirements;
CREATE TRIGGER framework_requirements_guard_tenant_trg
    BEFORE INSERT OR UPDATE OF tenant_id, framework_version_id ON framework_requirements
    FOR EACH ROW
    EXECUTE FUNCTION framework_requirements_guard_tenant();

CREATE OR REPLACE FUNCTION framework_versions_guard_requirement_tenant()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
SET row_security = off
AS $$
BEGIN
    IF NEW.tenant_id IS DISTINCT FROM OLD.tenant_id AND EXISTS (
        SELECT 1 FROM framework_requirements
        WHERE framework_version_id = OLD.id
          AND tenant_id IS DISTINCT FROM NEW.tenant_id
    ) THEN
        RAISE EXCEPTION 'framework_versions: version % has requirements of another tenant; its tenant_id cannot change',
            OLD.id
            USING ERRCODE = 'check_violation',
                  CONSTRAINT = 'framework_requirements_tenant_matches_version';
    END IF;
    RETURN NEW;
END;
$$;

REVOKE ALL ON FUNCTION framework_versions_guard_requirement_tenant() FROM PUBLIC;

DROP TRIGGER IF EXISTS framework_versions_guard_requirement_tenant_trg ON framework_versions;
CREATE TRIGGER framework_versions_guard_requirement_tenant_trg
    BEFORE UPDATE OF tenant_id ON framework_versions
    FOR EACH ROW
    EXECUTE FUNCTION framework_versions_guard_requirement_tenant();

-- ===== RLS =====
--
-- Four policies, not one tenant_or_catalog policy: a USING clause also serves
-- as WITH CHECK, which would admit writes to catalog rows. atlas_app holds
-- SELECT only; the write policies bound whatever grant comes later.

ALTER TABLE framework_requirements ENABLE ROW LEVEL SECURITY;
ALTER TABLE framework_requirements FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_read ON framework_requirements;
CREATE POLICY tenant_read ON framework_requirements
    FOR SELECT
    USING (tenant_id IS NULL OR current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS tenant_write ON framework_requirements;
CREATE POLICY tenant_write ON framework_requirements
    FOR INSERT
    WITH CHECK (current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS tenant_update ON framework_requirements;
CREATE POLICY tenant_update ON framework_requirements
    FOR UPDATE
    USING (current_tenant_matches(tenant_id))
    WITH CHECK (current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS tenant_delete ON framework_requirements;
CREATE POLICY tenant_delete ON framework_requirements
    FOR DELETE
    USING (current_tenant_matches(tenant_id));

-- ===== parents: atlas_app cannot reach bundled requirements through them =====

-- Restrictive: narrows the tenant_or_catalog policy for DELETE only.
DROP POLICY IF EXISTS own_tenant_delete ON frameworks;
CREATE POLICY own_tenant_delete ON frameworks
    AS RESTRICTIVE FOR DELETE
    USING (current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS own_tenant_delete ON framework_versions;
CREATE POLICY own_tenant_delete ON framework_versions
    AS RESTRICTIVE FOR DELETE
    USING (current_tenant_matches(tenant_id));

-- atlas_app updates two columns (20260612090000, slice 484 D2); the table-wide
-- UPDATE from init also covered tenant_id and framework_id.
REVOKE UPDATE ON frameworks, framework_versions FROM atlas_app;
GRANT UPDATE (status) ON framework_versions TO atlas_app;
GRANT UPDATE (latest_version_id) ON frameworks TO atlas_app;

-- ===== effective edges: hide edges of requirements the caller cannot see =====
--
-- The catalog arm never touched framework_requirements, so another tenant could
-- read the ids and rationale of a private requirement's edges through the view.
-- security_invoker makes the EXISTS bind the caller's RLS. Otherwise the body
-- is 20261106000000's.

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
-- Retired catalog edges never count (#1971, migration 20261014000000).
WHERE e.retired_at IS NULL
  AND EXISTS (
      SELECT 1 FROM framework_requirements r
      WHERE r.id = e.framework_requirement_id
  )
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

GRANT SELECT ON effective_fw_to_scf_edges TO atlas_app;
