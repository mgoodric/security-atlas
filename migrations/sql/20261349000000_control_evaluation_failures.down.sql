-- Reverse of 20261349000000_control_evaluation_failures.sql. The rows are
-- derived: the next failing evaluation writes them again.

DROP FUNCTION IF EXISTS control_current_freshness(UUID, UUID, TEXT, TIMESTAMPTZ);
DROP TABLE IF EXISTS control_evaluation_failures;
