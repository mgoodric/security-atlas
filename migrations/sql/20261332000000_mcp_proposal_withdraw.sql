-- #3228: a filer can withdraw their own pending MCP write proposal, and the
-- pending cap counts by person.

ALTER TABLE mcp_write_proposals
    ADD COLUMN IF NOT EXISTS created_by_principal TEXT NULL,
    ADD COLUMN IF NOT EXISTS withdrawn_at TIMESTAMPTZ NULL;

COMMENT ON COLUMN mcp_write_proposals.created_by_principal IS
    '#3228: credstore.PrincipalOf the filer, stable across that person''s tokens. NULL on rows filed before.';

ALTER TABLE mcp_write_proposals DROP CONSTRAINT mcp_wp_state_check;
ALTER TABLE mcp_write_proposals ADD CONSTRAINT mcp_wp_state_check
    CHECK (state IN ('ai_proposed', 'applied', 'rejected', 'withdrawn'));

ALTER TABLE mcp_write_proposals ADD CONSTRAINT mcp_wp_withdrawn_consistency
    CHECK ((state = 'withdrawn') = (withdrawn_at IS NOT NULL));

-- me_audit_log gains the withdrawal action. The action is added to whatever
-- list the constraint holds now rather than restating the list, so this
-- migration cannot drop an action another migration added.
DO $$
DECLARE
    def TEXT;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO STRICT def
    FROM pg_constraint
    WHERE conrelid = 'me_audit_log'::regclass AND conname = 'me_audit_log_action_check';

    IF position('''mcp_proposal_withdraw''' IN def) = 0 THEN
        ALTER TABLE me_audit_log DROP CONSTRAINT me_audit_log_action_check;
        EXECUTE 'ALTER TABLE me_audit_log ADD CONSTRAINT me_audit_log_action_check '
            || replace(def, 'ARRAY[', 'ARRAY[''mcp_proposal_withdraw''::text, ');
    END IF;
END $$;
