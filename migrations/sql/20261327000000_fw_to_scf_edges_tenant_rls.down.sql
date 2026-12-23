-- security-atlas -- #3251 rollback. Restores the schema as of 20261322000000.
--
-- Private edges become readable by every tenant again, and atlas_app can insert
-- catalog frameworks.

DROP POLICY IF EXISTS own_tenant_insert ON framework_versions;
DROP POLICY IF EXISTS own_tenant_insert ON frameworks;

DROP POLICY IF EXISTS requirement_update ON fw_to_scf_edges;
DROP POLICY IF EXISTS requirement_read ON fw_to_scf_edges;
ALTER TABLE fw_to_scf_edges NO FORCE ROW LEVEL SECURITY;
ALTER TABLE fw_to_scf_edges DISABLE ROW LEVEL SECURITY;
