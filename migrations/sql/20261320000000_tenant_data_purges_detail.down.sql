-- Reverse of 20261320000000_tenant_data_purges_detail.sql.
ALTER TABLE tenant_data_purges DROP CONSTRAINT IF EXISTS tenant_data_purges_kind_check;
ALTER TABLE tenant_data_purges
    DROP COLUMN IF EXISTS nulled,
    DROP COLUMN IF EXISTS catalog_purged,
    DROP COLUMN IF EXISTS tenant_purged;
