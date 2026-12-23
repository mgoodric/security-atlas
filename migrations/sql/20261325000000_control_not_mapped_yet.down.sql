-- Reverses 20261325000000. control_import_audit_log is append-only, and a
-- control or import row in the new state has no value the old CHECKs accept,
-- so this reversal refuses to run while any exists. The count includes
-- superseded control versions and the audit log, so mapping the controls
-- does not clear it: after one not-mapped approval the reversal refuses for
-- good unless the operator deliberately archives and removes those rows.

DO $$
DECLARE
    n bigint;
BEGIN
    SELECT (SELECT count(*) FROM controls WHERE anchor_fit = 'not_mapped_yet')
         + (SELECT count(*) FROM control_import_rows WHERE not_mapped)
         + (SELECT count(*) FROM control_import_audit_log WHERE not_mapped)
      INTO n;
    IF n > 0 THEN
        RAISE EXCEPTION '% row(s) are in the not-mapped-yet state; refusing to reverse', n
            USING HINT = 'Mapping the controls does not clear this: superseded versions and the append-only audit log count too. Archive and remove those rows deliberately before reversing 20261325000000.';
    END IF;
END
$$;

ALTER TABLE control_import_audit_log
    DROP CONSTRAINT IF EXISTS control_import_audit_log_approve_anchor;
ALTER TABLE control_import_audit_log
    DROP COLUMN IF EXISTS not_mapped;
ALTER TABLE control_import_audit_log
    ADD CONSTRAINT control_import_audit_log_approve_anchor
        CHECK (action <> 'approve' OR (scf_anchor_id IS NOT NULL AND control_id IS NOT NULL));

ALTER TABLE control_import_rows
    DROP CONSTRAINT IF EXISTS control_import_rows_approved_chk;
ALTER TABLE control_import_rows
    DROP COLUMN IF EXISTS not_mapped;
ALTER TABLE control_import_rows
    ADD CONSTRAINT control_import_rows_approved_chk
        CHECK (status <> 'approved' OR (
            human_approved
            AND human_approver IS NOT NULL AND length(human_approver) > 0
            AND control_id IS NOT NULL AND scf_anchor_id IS NOT NULL));

ALTER TABLE controls
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_not_mapped_unanchored,
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_valid,
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_note_required;
ALTER TABLE controls
    ADD CONSTRAINT controls_anchor_fit_valid
        CHECK (anchor_fit IN ('exact', 'partial', 'none')),
    ADD CONSTRAINT controls_anchor_fit_note_required
        CHECK (anchor_fit = 'exact' OR btrim(coalesce(anchor_fit_note, '')) <> '');
