-- Reverses 20261359000000_scf_edge_remap_lock_named.sql: the lock function
-- goes back to the no-argument form of 20261339000000.

CREATE OR REPLACE FUNCTION scf_edge_remap_lock_open_unchanged()
RETURNS SETOF UUID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
BEGIN
    IF coalesce(current_setting('app.current_tenant', true), '') <> '' THEN
        RAISE EXCEPTION 'edge-remap: refused under a tenant context'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN QUERY
        SELECT p.id FROM scf_edge_remap_proposals p
        WHERE p.class = 'unchanged' AND p.status = 'open'
          AND p.edge_id IN (SELECT scf_edge_remap_catalog_edge_ids())
        ORDER BY p.legacy_scf_id, p.id
        FOR UPDATE NOWAIT;
END;
$$;

REVOKE ALL ON FUNCTION scf_edge_remap_lock_open_unchanged() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION scf_edge_remap_lock_open_unchanged() TO atlas_app;

DROP FUNCTION IF EXISTS scf_edge_remap_lock_open_unchanged(UUID[]);
