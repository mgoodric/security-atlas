-- #3385: severity and close time for audit findings. A finding is a shared
-- root note with scope_type = 'finding'. audit_notes is append-only (slice
-- 029), so neither value is a column there: each rating and the close are
-- events, one row each, and the current severity is the latest rating.
--
-- Append-only the same way: tenant_read + tenant_write policies only, and
-- atlas_app holds SELECT plus INSERT on the columns it supplies. created_at is
-- not among them, so a close cannot be backdated: it is the server clock.

CREATE TABLE audit_finding_events (
    seq         BIGINT GENERATED ALWAYS AS IDENTITY,
    id          UUID NOT NULL,
    tenant_id   UUID NOT NULL,
    note_id     UUID NOT NULL,
    kind        TEXT NOT NULL,
    severity    TEXT NULL,
    reason      TEXT NULL,
    actor       TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),

    PRIMARY KEY (id),
    CONSTRAINT audit_finding_events_kind_chk
        CHECK (kind IN ('severity', 'closed')),
    CONSTRAINT audit_finding_events_severity_chk
        CHECK ((kind = 'severity' AND severity IS NOT NULL AND severity IN ('P0', 'P1', 'P2', 'P3'))
            OR (kind = 'closed' AND severity IS NULL)),
    -- A close always says why. A lowered rating must too; that needs the
    -- previous rating, so the store checks it.
    CONSTRAINT audit_finding_events_reason_chk
        CHECK (reason IS NULL OR length(btrim(reason)) BETWEEN 1 AND 500),
    CONSTRAINT audit_finding_events_close_reason_chk
        CHECK (kind <> 'closed' OR reason IS NOT NULL),
    CONSTRAINT audit_finding_events_actor_nonempty
        CHECK (length(actor) > 0),
    -- Composite: an event can only name a note of its own tenant.
    FOREIGN KEY (tenant_id, note_id)
        REFERENCES audit_notes (tenant_id, id) ON DELETE RESTRICT
);

-- One close per finding; there is no reopen.
CREATE UNIQUE INDEX audit_finding_events_one_close
    ON audit_finding_events (tenant_id, note_id) WHERE kind = 'closed';

CREATE INDEX idx_audit_finding_events_note
    ON audit_finding_events (tenant_id, note_id, seq);

-- Only a shared root finding note can carry events, and a closed finding
-- takes a rating only while it has none: one rating after the close, after
-- which the severity is fixed. Runs as the inserting role, so the lookups are
-- under its RLS policies.
CREATE OR REPLACE FUNCTION audit_finding_events_target()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM audit_notes n
         WHERE n.tenant_id = NEW.tenant_id
           AND n.id = NEW.note_id
           AND n.scope_type = 'finding'
           AND n.parent_note_id IS NULL
           AND n.visibility = 'shared'
    ) THEN
        RAISE EXCEPTION 'audit note % is not a finding', NEW.note_id
            USING ERRCODE = 'check_violation';
    END IF;
    -- Namespace 22 is advisorylock.AuditFinding. Without it two inserts at
    -- once would each see no rating.
    PERFORM pg_advisory_xact_lock(22, hashtext(NEW.note_id::text));
    IF NEW.kind = 'severity'
       AND EXISTS (SELECT 1 FROM audit_finding_events e
                    WHERE e.tenant_id = NEW.tenant_id AND e.note_id = NEW.note_id
                      AND e.kind = 'closed')
       AND EXISTS (SELECT 1 FROM audit_finding_events e
                    WHERE e.tenant_id = NEW.tenant_id AND e.note_id = NEW.note_id
                      AND e.kind = 'severity')
    THEN
        RAISE EXCEPTION 'finding % is closed, its severity is fixed', NEW.note_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER audit_finding_events_target_trg
    BEFORE INSERT ON audit_finding_events
    FOR EACH ROW
    EXECUTE FUNCTION audit_finding_events_target();

ALTER TABLE audit_finding_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_finding_events FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_read ON audit_finding_events
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON audit_finding_events
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));

GRANT SELECT ON audit_finding_events TO atlas_app;
GRANT INSERT (id, tenant_id, note_id, kind, severity, reason, actor)
    ON audit_finding_events TO atlas_app;
