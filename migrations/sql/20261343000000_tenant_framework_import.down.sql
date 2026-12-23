-- Reverses 20261343000000. Frameworks already uploaded stay; only the app
-- role's ability to add more goes. The audit log is dropped only when empty.
REVOKE INSERT ON framework_requirements FROM atlas_app;

DO $$
BEGIN
    IF to_regclass('framework_import_audit_log') IS NOT NULL THEN
        IF EXISTS (SELECT 1 FROM framework_import_audit_log) THEN
            RAISE EXCEPTION 'framework_import_audit_log has rows; export them before reverting';
        END IF;
        DROP TABLE framework_import_audit_log;
    END IF;
END $$;

DROP FUNCTION IF EXISTS framework_import_audit_log_append_only();
