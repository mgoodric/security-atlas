-- security-atlas -- #3220: tier transitions follow their edge's visibility.
--
-- The last edge table without RLS (3251 decisions log, "Not closed here"). It
-- holds edge ids and a note, and a note can carry rationale, so another
-- organisation must not read the rows of a private requirement's edges.
--
-- A row is visible when its edge is. The subquery runs as the caller, so
-- fw_to_scf_edges' requirement_read decides. IN, not a correlated EXISTS
-- (3251 D1). The tier route sets no tenant and keeps working on bundled edges.
-- There is no UPDATE or DELETE policy: atlas_app holds neither grant.
--
-- Reversible via 20261345000000_fw_to_scf_edge_tier_transitions_rls.down.sql.

ALTER TABLE fw_to_scf_edge_tier_transitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE fw_to_scf_edge_tier_transitions FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS edge_read ON fw_to_scf_edge_tier_transitions;
CREATE POLICY edge_read ON fw_to_scf_edge_tier_transitions
    FOR SELECT
    USING (edge_id IN (SELECT e.id FROM fw_to_scf_edges e));
DROP POLICY IF EXISTS edge_insert ON fw_to_scf_edge_tier_transitions;
CREATE POLICY edge_insert ON fw_to_scf_edge_tier_transitions
    FOR INSERT
    WITH CHECK (edge_id IN (SELECT e.id FROM fw_to_scf_edges e));
