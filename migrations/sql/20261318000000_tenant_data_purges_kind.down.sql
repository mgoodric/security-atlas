-- Reverse of 20261318000000_tenant_data_purges_kind.sql.
ALTER TABLE tenant_data_purges
    DROP COLUMN IF EXISTS subject,
    DROP COLUMN IF EXISTS kind;
