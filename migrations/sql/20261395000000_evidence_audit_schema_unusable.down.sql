-- security-atlas -- reverse 20261395000000_evidence_audit_schema_unusable.sql.
--
-- evidence_audit_log is append-only, so this reversal refuses to run while
-- any row is audited as rejected_schema_unusable. The narrower CHECK is added
-- NOT VALID, as in 20261310000000.

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM evidence_audit_log
               WHERE decision = 'rejected_schema_unusable') THEN
        RAISE EXCEPTION 'rejected_schema_unusable audit rows exist; refusing to drop audit evidence';
    END IF;
END $$;

ALTER TABLE evidence_audit_log
    DROP CONSTRAINT evidence_audit_log_decision_chk;

ALTER TABLE evidence_audit_log
    ADD CONSTRAINT evidence_audit_log_decision_chk
        CHECK (decision IN (
            'accepted',
            'deduplicated',
            'rejected_validation',
            'rejected_unknown_kind',
            'rejected_idempotency_mismatch',
            'rejected_scope_violation',
            'rejected_observed_at_skew',
            'rejected_oversized',
            'rejected_rate_limit',
            'rejected_unauthenticated',
            'rejected_concurrent_freeze',
            'rejected_internal_error'
        )) NOT VALID;
