-- Reverses 20261321000000. exception_audit_log is append-only, so this
-- reversal refuses to run while any row carries the new action: the operator
-- archives those rows deliberately first. With none left, the old CHECK is
-- restored and validated.

DO $$
DECLARE
    n bigint;
BEGIN
    SELECT count(*) INTO n FROM exception_audit_log WHERE action = 'control_carried_forward';
    IF n > 0 THEN
        RAISE EXCEPTION 'exception_audit_log holds % control_carried_forward row(s); refusing to delete audit history', n
            USING HINT = 'Archive and remove those rows deliberately before reversing 20261321000000.';
    END IF;
END
$$;

ALTER TABLE exception_audit_log
    DROP CONSTRAINT IF EXISTS exception_audit_log_action_chk;

ALTER TABLE exception_audit_log
    ADD CONSTRAINT exception_audit_log_action_chk
        CHECK (action IN ('requested', 'approved', 'denied', 'activated', 'expired', 'revoked'))
        NOT VALID;

ALTER TABLE exception_audit_log
    VALIDATE CONSTRAINT exception_audit_log_action_chk;
