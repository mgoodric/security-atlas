-- Reverse of 20261332000000_mcp_proposal_withdraw.sql.
-- Refuses to drop withdrawals or their audit rows.

DO $$
DECLARE
    def TEXT;
BEGIN
    IF EXISTS (SELECT 1 FROM mcp_write_proposals WHERE state = 'withdrawn')
       OR EXISTS (SELECT 1 FROM me_audit_log WHERE action = 'mcp_proposal_withdraw') THEN
        RAISE EXCEPTION 'withdrawn MCP write proposals exist; refusing to drop audit evidence';
    END IF;

    SELECT pg_get_constraintdef(oid) INTO STRICT def
    FROM pg_constraint
    WHERE conrelid = 'me_audit_log'::regclass AND conname = 'me_audit_log_action_check';
    ALTER TABLE me_audit_log DROP CONSTRAINT me_audit_log_action_check;
    EXECUTE 'ALTER TABLE me_audit_log ADD CONSTRAINT me_audit_log_action_check '
        || replace(def, '''mcp_proposal_withdraw''::text, ', '');
END $$;

ALTER TABLE mcp_write_proposals DROP CONSTRAINT mcp_wp_withdrawn_consistency;
ALTER TABLE mcp_write_proposals DROP CONSTRAINT mcp_wp_state_check;
ALTER TABLE mcp_write_proposals ADD CONSTRAINT mcp_wp_state_check
    CHECK (state IN ('ai_proposed', 'applied', 'rejected'));
ALTER TABLE mcp_write_proposals
    DROP COLUMN IF EXISTS created_by_principal,
    DROP COLUMN IF EXISTS withdrawn_at;
