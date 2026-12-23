-- security-atlas#3323: a run records where its artifact is, so that with
-- several replicas the restore check reads a backup from its own target.
--
-- NULL on rows written before this migration, and on a run that could not
-- reach its target. Such a row is never picked for a restore check.
--
-- Reversible via 20261347000000_backup_runs_location.down.sql.
ALTER TABLE backup_runs ADD COLUMN location TEXT;
