-- security-atlas -- a distinct evidence_audit_log decision for a push refused
-- because the stored schema of its kind and version does not compile or has
-- malformed x-redaction-rules (ingest.ErrSchemaUnusable). Retrying cannot
-- succeed, so it is not rejected_internal_error.
--
-- NOT VALID for the reason given in 20261310000000.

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
            'rejected_schema_unusable',
            'rejected_internal_error'
        )) NOT VALID;
