DROP POLICY IF EXISTS edge_insert ON fw_to_scf_edge_tier_transitions;
DROP POLICY IF EXISTS edge_read ON fw_to_scf_edge_tier_transitions;
ALTER TABLE fw_to_scf_edge_tier_transitions NO FORCE ROW LEVEL SECURITY;
ALTER TABLE fw_to_scf_edge_tier_transitions DISABLE ROW LEVEL SECURITY;
