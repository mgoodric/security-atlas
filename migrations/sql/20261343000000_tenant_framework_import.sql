-- #3219: an organisation adds its own framework from a CSV or XLSX file.
--
-- 1. atlas_app may INSERT framework requirements. The bounds were put in place
--    first (20261322000000): tenant_write admits only the caller's own tenant,
--    and the guard trigger refuses a tenant_id that differs from the version's,
--    so no requirement can be added to a bundled or another tenant's version.
--    No UPDATE or DELETE: a version is corrected by uploading a new one.
-- 2. framework_import_audit_log records each framework or version added.

GRANT INSERT ON framework_requirements TO atlas_app;

CREATE TABLE IF NOT EXISTS framework_import_audit_log (
    id                   UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id            UUID NOT NULL,
    -- No foreign keys: the record outlives the framework.
    framework_id         UUID NOT NULL,
    framework_version_id UUID NOT NULL,
    framework_name       TEXT NOT NULL,
    version              TEXT NOT NULL,
    action               TEXT NOT NULL
                         CONSTRAINT framework_import_audit_log_action_check
                         CHECK (action IN ('add_framework', 'add_version')),
    actor                TEXT NOT NULL
                         CONSTRAINT framework_import_audit_log_actor_nonempty
                         CHECK (length(actor) > 0),
    file_name            TEXT NOT NULL,
    file_sha256          TEXT NOT NULL,
    requirement_count    INTEGER NOT NULL,
    rejected_count       INTEGER NOT NULL,
    occurred_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    subject_module       TEXT NOT NULL DEFAULT 'core'
);

CREATE INDEX IF NOT EXISTS idx_framework_import_audit_log_tenant_occurred
    ON framework_import_audit_log (tenant_id, occurred_at DESC);

ALTER TABLE framework_import_audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE framework_import_audit_log FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_read ON framework_import_audit_log;
CREATE POLICY tenant_read ON framework_import_audit_log
    FOR SELECT USING (current_tenant_matches(tenant_id));
DROP POLICY IF EXISTS tenant_write ON framework_import_audit_log;
CREATE POLICY tenant_write ON framework_import_audit_log
    FOR INSERT WITH CHECK (current_tenant_matches(tenant_id));

GRANT SELECT, INSERT ON framework_import_audit_log TO atlas_app;

CREATE OR REPLACE FUNCTION framework_import_audit_log_append_only()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'framework_import_audit_log is append-only: % denied', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS framework_import_audit_log_append_only_trg ON framework_import_audit_log;
CREATE TRIGGER framework_import_audit_log_append_only_trg
    BEFORE UPDATE OR DELETE ON framework_import_audit_log
    FOR EACH ROW
    EXECUTE FUNCTION framework_import_audit_log_append_only();
