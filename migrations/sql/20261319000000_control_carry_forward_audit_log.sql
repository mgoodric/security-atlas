-- #3161: append-only record of every control carry-forward.
--
-- POST /v1/controls/{id}/carry-forward re-points a superseded control's links
-- to its successor. One row per committed call (a dry run writes nothing)
-- naming the old and new control id, the actor, and per-table row counts as
-- JSONB ({"<table>": {"moved": N, "left_behind": M}}). Append-only by RLS
-- construction (SELECT and INSERT policies only) and, for roles that bypass
-- RLS, by the BEFORE UPDATE OR DELETE trigger at the end of this file.

CREATE TABLE control_carry_forward_audit_log (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      UUID NOT NULL,
    occurred_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor          TEXT NOT NULL,
    old_control_id UUID NOT NULL,
    new_control_id UUID NOT NULL,
    counts         JSONB NOT NULL,
    subject_module TEXT NOT NULL DEFAULT 'core',

    CONSTRAINT control_carry_forward_audit_log_counts_object
        CHECK (jsonb_typeof(counts) = 'object')
    -- No foreign keys to controls: the log outlives the control rows it names.
);

CREATE INDEX control_carry_forward_audit_log_tenant_occurred
    ON control_carry_forward_audit_log (tenant_id, occurred_at DESC);

ALTER TABLE control_carry_forward_audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE control_carry_forward_audit_log FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_read ON control_carry_forward_audit_log
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON control_carry_forward_audit_log
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
-- Intentionally NO update / delete policies: append-only.

GRANT SELECT, INSERT ON control_carry_forward_audit_log TO atlas_app;

-- Append-only for every role, the owner included: RLS alone does not bind a
-- BYPASSRLS session.
CREATE OR REPLACE FUNCTION control_carry_forward_audit_log_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'control_carry_forward_audit_log is append-only: % denied', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER control_carry_forward_audit_log_append_only_trg
    BEFORE UPDATE OR DELETE ON control_carry_forward_audit_log
    FOR EACH ROW
    EXECUTE FUNCTION control_carry_forward_audit_log_append_only();
