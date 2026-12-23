-- security-atlas — #3256: the control_ref leg of the control -> evidence
-- binding had no index.
--
-- Readers bind a record to a control by control_id or by control_ref. Only
-- control_id was indexed, so the needs-attention "never had evidence" check
-- read the whole ledger once per owned control: 93.8 s for 500 controls over
-- 1,000,000 records.

CREATE INDEX IF NOT EXISTS idx_evidence_records_tenant_control_ref
    ON evidence_records (tenant_id, control_ref);
