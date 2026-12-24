-- security-atlas -- #3437: bulk approval of crosswalk edge remaps locks only
-- the proposals it names.
--
-- scf_edge_remap_lock_open_unchanged() locked every open unchanged proposal
-- with NOWAIT, so a decision on any one of them refused a bulk call that did
-- not name it. The replacement takes the ids. It is the same function
-- otherwise: SECURITY DEFINER (the app role holds no UPDATE privilege, so it
-- cannot lock the rows itself), refused under a tenant context (#2362) and
-- blind to private requirements' proposals (#3264).
--
-- Reversible via 20261359000000_scf_edge_remap_lock_named.down.sql.

CREATE OR REPLACE FUNCTION scf_edge_remap_lock_open_unchanged(p_ids UUID[])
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
        WHERE p.id = ANY(p_ids) AND p.class = 'unchanged' AND p.status = 'open'
          AND p.edge_id IN (SELECT scf_edge_remap_catalog_edge_ids())
        ORDER BY p.legacy_scf_id, p.id
        FOR UPDATE NOWAIT;
END;
$$;

REVOKE ALL ON FUNCTION scf_edge_remap_lock_open_unchanged(UUID[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION scf_edge_remap_lock_open_unchanged(UUID[]) TO atlas_app;

DROP FUNCTION IF EXISTS scf_edge_remap_lock_open_unchanged();
