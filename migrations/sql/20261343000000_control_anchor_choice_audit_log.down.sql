-- Reverse of 20261343000000_control_anchor_choice_audit_log.sql.
--
-- Its rows are audit evidence, so the down migration refuses while any exist.

DO $$
DECLARE
    n BIGINT;
BEGIN
    SELECT count(*) INTO n FROM control_anchor_choice_audit_log;
    IF n > 0 THEN
        RAISE EXCEPTION 'control_anchor_choice_audit_log holds % rows; refusing to drop audit evidence', n;
    END IF;
END $$;

DROP TABLE IF EXISTS control_anchor_choice_audit_log;
DROP FUNCTION IF EXISTS control_anchor_choice_audit_log_append_only();
