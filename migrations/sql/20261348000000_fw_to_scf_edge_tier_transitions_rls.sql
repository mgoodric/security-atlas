-- security-atlas -- #3220.
-- Tier transitions follow their edge's visibility, like the other edge tables.
--
-- Reversible via 20261348000000_fw_to_scf_edge_tier_transitions_rls.down.sql.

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
