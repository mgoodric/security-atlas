-- security-atlas — #3256: the control_ref leg of the control -> evidence
-- binding had no index.
--
-- Readers bind a record to a control by control_id or by control_ref. Only
-- control_id was indexed, so the needs-attention "never had evidence" check
-- read the whole ledger once per owned control: 93.8 s for 500 controls over
-- 1,000,000 records.
--
-- Partial, on refs no longer than a UUID's text (36): control_ref is free
-- text from the pusher with no length cap, and a btree refuses a key over
-- about 2.7 kB, which would reject the record. A query uses this index only
-- if it repeats the length(control_ref) <= 36 predicate. Not a hash index:
-- many records share one ref, where hash inserts and builds degrade badly.

CREATE INDEX IF NOT EXISTS idx_evidence_records_tenant_control_ref
    ON evidence_records (tenant_id, control_ref)
    WHERE length(control_ref) <= 36;
