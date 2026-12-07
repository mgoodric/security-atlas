-- security-atlas — tenant_data_purges: per-tenant detail and a closed set of
-- kinds (security-atlas#3172, follow-up to #3147).
--
-- BACKGROUND:
--
--   `atlas-cli catalog delete-framework` (#3147) records one `purged` list of
--   per-table row counts, catalog and tenant rows together, so the record
--   cannot say which tenants lost data or what a delete only changed. A
--   review of #3171 asked for the split, and for the kind column (added by
--   20261318000000) to refuse a value no purge writes.
--
-- WHAT IT DOES:
--
--   tenant_purged   tenant-owned rows removed, per table, with the tenant ids
--                   that owned them: [{"table", "rows", "tenant_ids"}].
--   catalog_purged  the rows that belonged to no tenant, per table.
--   nulled          rows outside the delete whose reference to a deleted row
--                   was set to NULL, per column.
--   kind CHECK      only the two operations that write this table.
--
--   Existing rows are unbound-row purges: the new columns take '[]', which is
--   what they would have recorded. The append-only trigger blocks UPDATE and
--   DELETE, not ALTER TABLE, so the defaults backfill.
--
-- IDEMPOTENCY / REVERSIBILITY:
--
--   ADD COLUMN IF NOT EXISTS; the constraint is dropped before it is added.
--   The down migration drops the columns and the constraint.

ALTER TABLE tenant_data_purges
    ADD COLUMN IF NOT EXISTS tenant_purged  JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS catalog_purged JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS nulled         JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE tenant_data_purges DROP CONSTRAINT IF EXISTS tenant_data_purges_kind_check;
ALTER TABLE tenant_data_purges
    ADD CONSTRAINT tenant_data_purges_kind_check
    CHECK (kind IN ('unbound_rows', 'framework_delete'));

COMMENT ON COLUMN tenant_data_purges.tenant_purged IS
    'security-atlas#3172: tenant-owned rows a framework_delete removed, per table, with the owning tenant ids. A subset of purged.';
COMMENT ON COLUMN tenant_data_purges.catalog_purged IS
    'security-atlas#3172: the rows with no tenant a framework_delete removed, per table. purged is catalog_purged plus tenant_purged, table by table.';
COMMENT ON COLUMN tenant_data_purges.nulled IS
    'security-atlas#3172: rows outside the delete whose foreign key to a deleted row was set to NULL, per column.';
