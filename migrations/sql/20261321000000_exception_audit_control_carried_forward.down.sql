-- Reverses 20261321000000. Rows already written with the new action would
-- violate the restored CHECK, so the constraint is re-added NOT VALID: it
-- binds new writes and leaves the append-only history untouched.

ALTER TABLE exception_audit_log
    DROP CONSTRAINT IF EXISTS exception_audit_log_action_chk;

ALTER TABLE exception_audit_log
    ADD CONSTRAINT exception_audit_log_action_chk
        CHECK (action IN ('requested', 'approved', 'denied', 'activated', 'expired', 'revoked'))
        NOT VALID;
