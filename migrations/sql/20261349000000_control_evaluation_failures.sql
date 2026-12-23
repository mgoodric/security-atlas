-- #3263: a control whose latest live evaluation failed or timed out is marked
-- as such. control_evaluations is the ledger of results and every reader takes
-- its latest row as the control's state, so a failure is not a row there: it
-- is kept here, one row per control, next to the last good state. The next
-- successful live evaluation deletes the row.

CREATE TABLE control_evaluation_failures (
    tenant_id       UUID NOT NULL,
    control_id      UUID NOT NULL,
    -- A closed code, never the error text: a database error can quote values
    -- from an evidence payload.
    reason          TEXT NOT NULL,
    trigger         TEXT NOT NULL,
    failed_at       TIMESTAMPTZ NOT NULL,
    first_failed_at TIMESTAMPTZ NOT NULL,

    PRIMARY KEY (tenant_id, control_id),
    CONSTRAINT control_evaluation_failures_reason_chk
        CHECK (reason IN ('timeout', 'unevaluable', 'query_failed', 'internal')),
    FOREIGN KEY (tenant_id, control_id)
        REFERENCES controls (tenant_id, id) ON DELETE CASCADE
);

ALTER TABLE control_evaluation_failures ENABLE ROW LEVEL SECURITY;
ALTER TABLE control_evaluation_failures FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_read ON control_evaluation_failures
    FOR SELECT USING (current_tenant_matches(tenant_id));
CREATE POLICY tenant_write ON control_evaluation_failures
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_update ON control_evaluation_failures
    FOR UPDATE USING (current_tenant_matches(tenant_id))
    WITH CHECK (current_tenant_matches(tenant_id));
CREATE POLICY tenant_delete ON control_evaluation_failures
    FOR DELETE USING (current_tenant_matches(tenant_id));

GRANT SELECT, INSERT, UPDATE, DELETE ON control_evaluation_failures TO atlas_app;

-- A stored freshness_status is as old as the evaluation that wrote it. While
-- evaluation keeps failing nothing rewrites it, so the current-state reads
-- take it through this function: 'fresh' becomes 'stale' once the newest
-- evidence is past the control's window. The CASE mirrors
-- freshnessMaxAgeTable (calendar_freshness_sync_test.go pins it).
CREATE OR REPLACE FUNCTION control_current_freshness(
    p_tenant UUID, p_control UUID, p_status TEXT, p_last_observed TIMESTAMPTZ
) RETURNS TEXT
LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN p_status = 'fresh' AND EXISTS (
            SELECT 1
            FROM control_evaluation_failures f
            JOIN controls c ON c.tenant_id = f.tenant_id AND c.id = f.control_id
            WHERE f.tenant_id = p_tenant AND f.control_id = p_control
              AND p_last_observed < now() - CASE c.freshness_class
                    WHEN 'realtime'  THEN INTERVAL '1 day'
                    WHEN 'daily'     THEN INTERVAL '7 days'
                    WHEN 'weekly'    THEN INTERVAL '30 days'
                    WHEN 'monthly'   THEN INTERVAL '90 days'
                    WHEN 'quarterly' THEN INTERVAL '120 days'
                    WHEN 'annual'    THEN INTERVAL '400 days'
                    ELSE INTERVAL '90 days'
                  END)
        THEN 'stale'
        ELSE p_status
    END
$$;
