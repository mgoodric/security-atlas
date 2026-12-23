-- #3179: a control carry-forward (POST /v1/controls/{id}/carry-forward, #3161)
-- re-points an exception from a superseded control to its successor. Each
-- moved exception gets one exception_audit_log row, in the carry-forward's
-- transaction, so the exception's own history shows the move. The state does
-- not change: from_state and to_state both carry the current status, and the
-- reason names the old and new control ids.
--
-- The full action list from 20261127000000_exception_revoke.sql plus the new
-- verb. to_state is unchanged.

ALTER TABLE exception_audit_log
    DROP CONSTRAINT IF EXISTS exception_audit_log_action_chk;

ALTER TABLE exception_audit_log
    ADD CONSTRAINT exception_audit_log_action_chk
        CHECK (action IN ('requested', 'approved', 'denied', 'activated', 'expired', 'revoked',
                          'control_carried_forward'));
