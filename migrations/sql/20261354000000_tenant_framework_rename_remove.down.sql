-- Reverses 20261354000000. It stops once a rename or removal has been
-- recorded: the audit log is append-only and is not rewritten here.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM framework_import_audit_log
                WHERE action NOT IN ('add_framework', 'add_version')) THEN
        RAISE EXCEPTION 'framework_import_audit_log records renames or removals; export them before reverting';
    END IF;
END $$;

ALTER TABLE framework_import_audit_log
    DROP CONSTRAINT IF EXISTS framework_import_audit_log_action_check;
ALTER TABLE framework_import_audit_log
    ALTER COLUMN framework_version_id SET NOT NULL,
    ALTER COLUMN version SET NOT NULL,
    ALTER COLUMN file_name SET NOT NULL,
    ALTER COLUMN file_sha256 SET NOT NULL,
    DROP COLUMN IF EXISTS previous_name;
ALTER TABLE framework_import_audit_log
    ADD CONSTRAINT framework_import_audit_log_action_check
    CHECK (action IN ('add_framework', 'add_version'));

DROP TRIGGER IF EXISTS board_briefs_lock_framework_versions_trg ON board_briefs;
DROP TRIGGER IF EXISTS board_packs_lock_framework_versions_trg ON board_packs;
DROP FUNCTION IF EXISTS board_content_lock_framework_versions();
DROP TRIGGER IF EXISTS controls_lock_tested_under_framework_trg ON controls;
DROP FUNCTION IF EXISTS controls_lock_tested_under_framework();
DROP TRIGGER IF EXISTS frameworks_guard_rename_trg ON frameworks;
DROP FUNCTION IF EXISTS frameworks_guard_rename();
REVOKE UPDATE (name, slug) ON frameworks FROM atlas_app;
