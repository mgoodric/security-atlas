-- #3215: append-only record of every anchor choice made on a control that had
-- no SCF anchor: a person mapped it (with the fit they stated) or confirmed
-- that no SCF control fits. One row per choice, written in the choice's own
-- transaction. Append-only by RLS construction (SELECT and INSERT policies
-- only) and, for roles that bypass RLS, by the trigger at the end.

CREATE TABLE control_anchor_choice_audit_log (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      UUID NOT NULL,
    occurred_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor          TEXT NOT NULL,
    action         TEXT NOT NULL,
    old_control_id UUID NOT NULL,
    new_control_id UUID NOT NULL,
    anchor_fit     TEXT NOT NULL,
    anchor_fit_note TEXT,
    scf_id         TEXT,
    scf_release    TEXT,
    subject_module TEXT NOT NULL DEFAULT 'core',

    CONSTRAINT control_anchor_choice_audit_log_action
        CHECK (action IN ('mapped', 'no_fit'))
    -- No foreign keys to controls: the log outlives the control rows it names.
);

CREATE INDEX control_anchor_choice_audit_log_tenant_occurred
    ON control_anchor_choice_audit_log (tenant_id, occurred_at DESC);

ALTER TABLE control_anchor_choice_audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE control_anchor_choice_audit_log FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_read ON control_anchor_choice_audit_log
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON control_anchor_choice_audit_log
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
-- Intentionally NO update / delete policies: append-only.

GRANT SELECT, INSERT ON control_anchor_choice_audit_log TO atlas_app;

-- Append-only for every role, the owner included: RLS alone does not bind a
-- BYPASSRLS session.
CREATE OR REPLACE FUNCTION control_anchor_choice_audit_log_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'control_anchor_choice_audit_log is append-only: % denied', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER control_anchor_choice_audit_log_append_only_trg
    BEFORE UPDATE OR DELETE ON control_anchor_choice_audit_log
    FOR EACH ROW
    EXECUTE FUNCTION control_anchor_choice_audit_log_append_only();
