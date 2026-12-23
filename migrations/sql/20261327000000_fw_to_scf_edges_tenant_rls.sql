-- security-atlas -- #3251: a private framework's edges are visible only to its
-- organisation, and the application role can't create catalog frameworks.
--
-- 20261322000000 gave framework_requirements a tenant and hid private edges in
-- effective_fw_to_scf_edges. The base table stayed readable, rationale
-- included, and its tier column writable.
--
-- Constitutional invariant 6: isolation is enforced by the database.
--
-- Reversible via 20261327000000_fw_to_scf_edges_tenant_rls.down.sql.

-- ===== edges follow their requirement =====
--
-- An edge has no tenant of its own: it is visible when its requirement is. The
-- subquery runs as the caller, so framework_requirements' tenant_read decides.
--
-- IN, not a correlated EXISTS: it is hashed once per query. The EXISTS form made
-- the planner estimate one edge and took FrameworkPosture from 3 ms to 480 ms
-- on 6,000 edges.
--
-- UPDATE needs the same test (atlas_app flips mapping_tier with no tenant set,
-- which must keep working on bundled edges). There is no INSERT or DELETE
-- policy: atlas_app holds neither grant, and RLS refuses both if it ever does.

ALTER TABLE fw_to_scf_edges ENABLE ROW LEVEL SECURITY;
ALTER TABLE fw_to_scf_edges FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS requirement_read ON fw_to_scf_edges;
CREATE POLICY requirement_read ON fw_to_scf_edges
    FOR SELECT
    USING (framework_requirement_id IN (SELECT r.id FROM framework_requirements r));
DROP POLICY IF EXISTS requirement_update ON fw_to_scf_edges;
CREATE POLICY requirement_update ON fw_to_scf_edges
    FOR UPDATE
    USING (framework_requirement_id IN (SELECT r.id FROM framework_requirements r));

-- ===== no NULL-tenant inserts =====
--
-- tenant_or_catalog's USING clause also serves as the insert check, so it
-- admitted tenant_id NULL: a row every tenant sees. Restrictive: narrows INSERT
-- only. The catalog importers run as atlas_migrate, which bypasses RLS.

DROP POLICY IF EXISTS own_tenant_insert ON frameworks;
CREATE POLICY own_tenant_insert ON frameworks
    AS RESTRICTIVE FOR INSERT
    WITH CHECK (current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS own_tenant_insert ON framework_versions;
CREATE POLICY own_tenant_insert ON framework_versions
    AS RESTRICTIVE FOR INSERT
    WITH CHECK (current_tenant_matches(tenant_id));
