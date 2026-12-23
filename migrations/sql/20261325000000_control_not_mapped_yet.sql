-- security-atlas — a control that is not mapped to an SCF anchor yet (#3214).
--
-- anchor_fit gains 'not_mapped_yet': nobody has decided which SCF control
-- fits, so there is no anchor and no note is owed. It differs from 'none',
-- where a person decided that no SCF control fits and wrote why.
--
-- Coverage credit flows through scf_anchor_id, so the new state may never
-- carry an anchor.
--
-- A control import row can be approved in this state. An approval and its
-- audit row still name an anchor, or say explicitly that there is none yet.

ALTER TABLE controls
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_valid,
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_note_required,
    DROP CONSTRAINT IF EXISTS controls_anchor_fit_not_mapped_unanchored;

ALTER TABLE controls
    ADD CONSTRAINT controls_anchor_fit_valid
        CHECK (anchor_fit IN ('exact', 'partial', 'none', 'not_mapped_yet')),
    ADD CONSTRAINT controls_anchor_fit_note_required
        CHECK (anchor_fit IN ('exact', 'not_mapped_yet') OR btrim(coalesce(anchor_fit_note, '')) <> ''),
    ADD CONSTRAINT controls_anchor_fit_not_mapped_unanchored
        CHECK (anchor_fit <> 'not_mapped_yet' OR (scf_anchor_id IS NULL AND scf_id IS NULL));

ALTER TABLE control_import_rows
    ADD COLUMN IF NOT EXISTS not_mapped BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE control_import_rows
    DROP CONSTRAINT IF EXISTS control_import_rows_approved_chk;

ALTER TABLE control_import_rows
    ADD CONSTRAINT control_import_rows_approved_chk
        CHECK (status <> 'approved' OR (
            human_approved
            AND human_approver IS NOT NULL AND length(human_approver) > 0
            AND control_id IS NOT NULL
            AND (scf_anchor_id IS NULL) = not_mapped));

ALTER TABLE control_import_audit_log
    ADD COLUMN IF NOT EXISTS not_mapped BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE control_import_audit_log
    DROP CONSTRAINT IF EXISTS control_import_audit_log_approve_anchor;

ALTER TABLE control_import_audit_log
    ADD CONSTRAINT control_import_audit_log_approve_anchor
        CHECK (action <> 'approve' OR (
            control_id IS NOT NULL AND (scf_anchor_id IS NULL) = not_mapped));
