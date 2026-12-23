-- security-atlas#3216: the organisation's own control ID.
--
-- One rule for every surface that names a control: the own ID is the id of
-- the FIRST external_refs entry, in manifest order, with system
-- 'organisation' and kind 'reference' (what a control import writes).
-- A reference under any other system (an auditor's control number) and a
-- tested_under entry are not the organisation's own ID. '' means none, and
-- the control is shown by its SCF code as before.

CREATE OR REPLACE FUNCTION control_own_id(p_external_refs JSONB) RETURNS TEXT
    LANGUAGE sql
    IMMUTABLE
    PARALLEL SAFE
AS $$
    SELECT coalesce((
        SELECT r.ref->>'id'
        FROM jsonb_array_elements(p_external_refs) WITH ORDINALITY AS r(ref, ord)
        WHERE r.ref->>'system' = 'organisation' AND r.ref->>'kind' = 'reference'
        ORDER BY r.ord
        LIMIT 1
    ), '')
$$;

COMMENT ON FUNCTION control_own_id(JSONB) IS
    'The organisation''s own control ID from controls.external_refs: first '
    'entry with system=organisation and kind=reference, else '''' (#3216).';

GRANT EXECUTE ON FUNCTION control_own_id(JSONB) TO atlas_app;
