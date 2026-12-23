-- security-atlas — #3256: the control_ref leg of the control -> evidence
-- binding had no index.
--
-- Readers bind a record to a control by control_id or by control_ref. Only
-- control_id was indexed, so the needs-attention "never had evidence" check
-- read the whole ledger once per owned control: 93.8 s for 500 controls over
-- 1,000,000 records.

--
-- A hash index, not a btree on (tenant_id, control_ref): control_ref is
-- free text from the pusher with no length cap, and a btree refuses a key
-- over about 2.7 kB, which would reject the record. The lookup is equality
-- only, and RLS still applies tenant_id.

CREATE INDEX IF NOT EXISTS idx_evidence_records_control_ref
    ON evidence_records USING hash (control_ref);
