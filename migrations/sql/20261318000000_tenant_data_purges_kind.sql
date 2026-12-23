-- security-atlas — tenant_data_purges records every destructive cross-tenant
-- delete, not only the unbound-row purge (security-atlas#3147).
--
-- BACKGROUND:
--
--   tenant_data_purges (20260813000000, #1876) was written for one operation,
--   `atlas-cli oauth unbound-rows --purge`. `atlas-cli catalog
--   delete-framework` (#3147) removes a global framework and, with
--   --delete-tenant-data, the tenant rows that hang off it. ADR 0032 wants one
--   mechanism and one trail for that kind of delete, so the same table records
--   it.
--
-- WHAT IT DOES:
--
--   Adds kind (which operation wrote the row) and subject (what it acted on:
--   the framework slug for a framework delete, empty for an unbound-row
--   purge). Existing rows are unbound-row purges and take the default. The
--   append-only trigger blocks UPDATE and DELETE, not ALTER TABLE, so the
--   default backfills the existing rows.
--
-- IDEMPOTENCY / REVERSIBILITY:
--
--   ADD COLUMN IF NOT EXISTS. The down migration drops both columns.

ALTER TABLE tenant_data_purges
    ADD COLUMN IF NOT EXISTS kind    TEXT NOT NULL DEFAULT 'unbound_rows',
    ADD COLUMN IF NOT EXISTS subject TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN tenant_data_purges.kind IS
    'security-atlas#3147: the operation that wrote the row: unbound_rows (atlas-cli oauth unbound-rows --purge) or framework_delete (atlas-cli catalog delete-framework).';
COMMENT ON COLUMN tenant_data_purges.subject IS
    'security-atlas#3147: what the operation acted on (the framework slug for framework_delete); empty for unbound_rows.';
