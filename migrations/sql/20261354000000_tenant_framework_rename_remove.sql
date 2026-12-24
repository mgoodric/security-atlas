-- #3327: an organisation renames or removes a framework it uploaded, while
-- nothing uses it.
--
-- 1. atlas_app may UPDATE frameworks.name and .slug. A trigger keeps that to
--    the caller's own rows: the tenant_or_catalog policy also admits bundled
--    rows to an UPDATE.
-- 2. Two uses name a framework with no foreign key: a control's tested_under
--    slug, and a version id inside a board pack's or brief's content. Writing
--    one now locks the organisation's framework row, so it can't commit
--    beside a rename or removal that holds that row FOR UPDATE. Scopes,
--    audit periods and control imports have a foreign key to the version,
--    which takes the same kind of lock. Custom mappings reference a
--    requirement; the overlay delete guard (20261237000000) covers those.
-- 3. framework_import_audit_log also records rename and removal. Those come
--    from no file, so the file columns become nullable.
--
-- DELETE on frameworks and framework_versions is not new (init), and is held
-- to the caller's own rows by own_tenant_delete (20261322000000).

GRANT UPDATE (name, slug) ON frameworks TO atlas_app;

CREATE OR REPLACE FUNCTION frameworks_guard_rename()
RETURNS TRIGGER AS $$
BEGIN
    IF (OLD.tenant_id IS NULL OR NOT current_tenant_matches(OLD.tenant_id))
       AND NOT (SELECT r.rolsuper OR r.rolbypassrls FROM pg_roles r WHERE r.rolname = current_user) THEN
        RAISE EXCEPTION 'frameworks: only the owning tenant may rename framework %', OLD.id
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS frameworks_guard_rename_trg ON frameworks;
CREATE TRIGGER frameworks_guard_rename_trg
    BEFORE UPDATE OF name, slug ON frameworks
    FOR EACH ROW EXECUTE FUNCTION frameworks_guard_rename();

CREATE OR REPLACE FUNCTION controls_lock_tested_under_framework()
RETURNS TRIGGER AS $$
DECLARE
    used RECORD;
BEGIN
    IF jsonb_typeof(NEW.external_refs) IS DISTINCT FROM 'array' THEN
        RETURN NEW;
    END IF;
    FOR used IN
        SELECT f.id, f.slug FROM frameworks f
         WHERE f.tenant_id = NEW.tenant_id
           AND f.slug IN (SELECT ref->>'system' FROM jsonb_array_elements(NEW.external_refs) ref
                           WHERE ref->>'kind' = 'tested_under')
         ORDER BY f.id
    LOOP
        PERFORM 1 FROM frameworks f WHERE f.id = used.id AND f.slug = used.slug FOR KEY SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'framework % was renamed or removed while this control was being saved; try again', used.slug
                USING ERRCODE = 'serialization_failure',
                      CONSTRAINT = 'controls_tested_under_framework';
        END IF;
    END LOOP;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS controls_lock_tested_under_framework_trg ON controls;
CREATE TRIGGER controls_lock_tested_under_framework_trg
    BEFORE INSERT OR UPDATE OF external_refs ON controls
    FOR EACH ROW EXECUTE FUNCTION controls_lock_tested_under_framework();

-- A version removed while the report was being written stays in the report:
-- it is a snapshot of what was true when it was read.
CREATE OR REPLACE FUNCTION board_content_lock_framework_versions()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM 1 FROM framework_versions v
      WHERE v.tenant_id = NEW.tenant_id
        AND position(v.id::text IN NEW.content::text) > 0
      ORDER BY v.id
      FOR KEY SHARE;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS board_packs_lock_framework_versions_trg ON board_packs;
CREATE TRIGGER board_packs_lock_framework_versions_trg
    BEFORE INSERT OR UPDATE OF content ON board_packs
    FOR EACH ROW EXECUTE FUNCTION board_content_lock_framework_versions();

DROP TRIGGER IF EXISTS board_briefs_lock_framework_versions_trg ON board_briefs;
CREATE TRIGGER board_briefs_lock_framework_versions_trg
    BEFORE INSERT OR UPDATE OF content ON board_briefs
    FOR EACH ROW EXECUTE FUNCTION board_content_lock_framework_versions();

ALTER TABLE framework_import_audit_log
    ADD COLUMN IF NOT EXISTS previous_name TEXT NULL,
    ALTER COLUMN framework_version_id DROP NOT NULL,
    ALTER COLUMN version DROP NOT NULL,
    ALTER COLUMN file_name DROP NOT NULL,
    ALTER COLUMN file_sha256 DROP NOT NULL;

ALTER TABLE framework_import_audit_log
    DROP CONSTRAINT IF EXISTS framework_import_audit_log_action_check;
ALTER TABLE framework_import_audit_log
    ADD CONSTRAINT framework_import_audit_log_action_check CHECK (
        CASE action
            WHEN 'add_framework' THEN num_nulls(framework_version_id, version, file_name, file_sha256) = 0
            WHEN 'add_version' THEN num_nulls(framework_version_id, version, file_name, file_sha256) = 0
            WHEN 'rename_framework' THEN previous_name IS NOT NULL
            WHEN 'remove_version' THEN num_nulls(framework_version_id, version) = 0
            WHEN 'remove_framework' THEN true
            ELSE false
        END);
