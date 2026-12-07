-- Reverse of 20261319000000_control_carry_forward_audit_log.sql.
--
-- Its rows are audit evidence, so the down migration refuses while any exist.

DO $$
DECLARE
    n BIGINT;
BEGIN
    SELECT count(*) INTO n FROM control_carry_forward_audit_log;
    IF n > 0 THEN
        RAISE EXCEPTION 'control_carry_forward_audit_log holds % rows; refusing to drop audit evidence', n;
    END IF;
END $$;

DROP TABLE IF EXISTS control_carry_forward_audit_log;
DROP FUNCTION IF EXISTS control_carry_forward_audit_log_append_only();
