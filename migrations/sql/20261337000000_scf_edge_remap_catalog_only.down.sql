-- Reverses 20261337000000_scf_edge_remap_catalog_only.sql.

DROP POLICY IF EXISTS proposal_read ON scf_edge_remap_decisions;
ALTER TABLE scf_edge_remap_decisions NO FORCE ROW LEVEL SECURITY;
ALTER TABLE scf_edge_remap_decisions DISABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS catalog_read ON scf_edge_remap_proposals;
ALTER TABLE scf_edge_remap_proposals NO FORCE ROW LEVEL SECURITY;
ALTER TABLE scf_edge_remap_proposals DISABLE ROW LEVEL SECURITY;

CREATE OR REPLACE FUNCTION scf_edge_remap_decide(
    p_proposal_id UUID,
    p_decision    TEXT,
    p_scf_id      TEXT,
    p_reason      TEXT,
    p_decided_by  TEXT,
    p_bulk        BOOLEAN
)
RETURNS scf_edge_remap_decisions
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    p        scf_edge_remap_proposals%ROWTYPE;
    e        fw_to_scf_edges%ROWTYPE;
    code     TEXT;
    anchor   UUID;
    new_edge UUID;
    reason   TEXT := NULLIF(btrim(COALESCE(p_reason, '')), '');
    d        scf_edge_remap_decisions%ROWTYPE;
BEGIN
    -- A catalog act, as in #2362: a caller in a tenant context has no
    -- business here. The super-admin store never sets one.
    IF coalesce(current_setting('app.current_tenant', true), '') <> '' THEN
        RAISE EXCEPTION 'edge-remap: refused under a tenant context'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF p_decision NOT IN ('approved', 'rejected', 'kept_legacy') THEN
        RAISE EXCEPTION 'edge-remap: unknown decision %', p_decision USING ERRCODE = 'check_violation';
    END IF;
    IF btrim(COALESCE(p_decided_by, '')) = '' THEN
        RAISE EXCEPTION 'edge-remap: decider required' USING ERRCODE = 'check_violation';
    END IF;

    SELECT * INTO p FROM scf_edge_remap_proposals WHERE id = p_proposal_id FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'edge-remap: not found' USING ERRCODE = 'no_data_found';
    END IF;
    -- open and rejected may still be decided; a reject needs an open one.
    IF p.status NOT IN ('open', 'rejected') OR (p_decision = 'rejected' AND p.status <> 'open') THEN
        RAISE EXCEPTION 'edge-remap: decided (status %)', p.status USING ERRCODE = 'check_violation';
    END IF;

    IF p_decision = 'approved' THEN
        code := NULLIF(btrim(COALESCE(p_scf_id, '')), '');
        IF code IS NULL THEN
            IF p.class IN ('split', 'no_successor') OR cardinality(p.successor_scf_ids) <> 1 THEN
                RAISE EXCEPTION 'edge-remap: anchor required (class %)', p.class USING ERRCODE = 'check_violation';
            END IF;
            code := p.successor_scf_ids[1];
        END IF;

        SELECT * INTO e FROM fw_to_scf_edges WHERE id = p.edge_id FOR UPDATE;
        IF NOT FOUND OR e.retired_at IS NOT NULL OR e.scf_anchor_id <> p.legacy_anchor_id THEN
            RAISE EXCEPTION 'edge-remap: edge changed' USING ERRCODE = 'check_violation';
        END IF;

        SELECT a.id INTO anchor FROM scf_anchors a
        WHERE a.framework_version_id = p.target_framework_version_id AND a.scf_id = code;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'edge-remap: anchor not in release (% in %)', code, p.target_release
                USING ERRCODE = 'check_violation';
        END IF;

        IF EXISTS (SELECT 1 FROM fw_to_scf_edges x
                   WHERE x.framework_requirement_id = e.framework_requirement_id
                     AND x.scf_anchor_id = anchor) THEN
            RAISE EXCEPTION 'edge-remap: edge exists (% already maps to %)', e.framework_requirement_id, code
                USING ERRCODE = 'unique_violation';
        END IF;

        new_edge := gen_random_uuid();
        INSERT INTO fw_to_scf_edges (
            id, framework_requirement_id, scf_anchor_id, relationship_type,
            strength, source_attribution, rationale, mapping_tier, crosswalk_source)
        VALUES (
            new_edge, e.framework_requirement_id, anchor, e.relationship_type,
            e.strength, e.source_attribution, e.rationale, e.mapping_tier,
            'scf-remap:' || p.id::text);

        UPDATE scf_edge_remap_proposals
        SET status = 'approved', target_anchor_id = anchor, new_edge_id = new_edge
        WHERE id = p.id;
    ELSE
        UPDATE scf_edge_remap_proposals SET status = p_decision WHERE id = p.id;
    END IF;

    INSERT INTO scf_edge_remap_decisions (
        proposal_id, decision, bulk, legacy_edge_id, legacy_anchor_id,
        legacy_scf_id, legacy_release, new_edge_id, new_anchor_id,
        new_scf_id, new_release, reason, decided_by)
    VALUES (
        p.id, p_decision, COALESCE(p_bulk, false), p.edge_id, p.legacy_anchor_id,
        p.legacy_scf_id, p.legacy_release, new_edge, anchor,
        CASE WHEN p_decision = 'approved' THEN code END,
        CASE WHEN p_decision = 'approved' THEN p.target_release END,
        reason, btrim(p_decided_by))
    RETURNING * INTO d;
    RETURN d;
END;
$$;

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
        ORDER BY p.legacy_scf_id, p.id
        FOR UPDATE NOWAIT;
END;
$$;

DROP FUNCTION IF EXISTS scf_edge_remap_catalog_edge_ids();
