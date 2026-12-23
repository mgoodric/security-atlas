-- backup_runs — slice 510 automated-backup status/audit ledger.
--
-- DEPLOYMENT-scope (no tenant_id): a backup is a full cross-tenant operation.
-- Granted to atlas_migrate ONLY (P0-510-1 / AC-7) — the in-process backup
-- scheduler runs as the BYPASSRLS migrator role; no tenant-facing handler
-- (atlas_app) can reach this table. Append-only: INSERT begins a run, the
-- narrow Finish* updates transition outcome once; no DELETE query exists.

-- name: StartBackupRun :one
-- Insert a run in the `running` state. kind is 'backup' or 'verify'.
INSERT INTO backup_runs (kind, target_kind, artifact_name, location)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: FinishBackupRunSucceeded :one
-- Transition a run to succeeded with the produced/verified artifact details.
UPDATE backup_runs
SET outcome      = 'succeeded',
    artifact_name = COALESCE($2, artifact_name),
    size_bytes   = $3,
    content_hash = $4,
    detail       = $5,
    finished_at  = now()
WHERE id = $1
RETURNING *;

-- name: FinishBackupRunFailed :one
-- Transition a run to failed with a short reason. Never carries credentials.
UPDATE backup_runs
SET outcome     = 'failed',
    detail      = $2,
    finished_at = now()
WHERE id = $1
RETURNING *;

-- name: ListRecentBackupRuns :many
-- Latest runs of a kind, newest first — backs the deployment status surface.
SELECT *
FROM backup_runs
WHERE kind = $1
ORDER BY started_at DESC
LIMIT $2;

-- name: LatestSucceededBackup :one
-- The most recent successful backup run at any location.
SELECT *
FROM backup_runs
WHERE kind = 'backup' AND outcome = 'succeeded'
ORDER BY started_at DESC
LIMIT 1;

-- name: LatestSucceededBackupAt :one
-- The most recent successful backup at one location — what restore-verification
-- restores (#3323).
SELECT *
FROM backup_runs
WHERE kind = 'backup' AND outcome = 'succeeded' AND location = sqlc.arg(location)::text
  AND started_at <= now()
ORDER BY started_at DESC
LIMIT 1;

-- name: LastSucceededRun :one
-- When a run of this kind last succeeded at this location, and the database's
-- clock, which every replica shares. A success dated after now, left by a clock
-- that was since set back, does not count (#3323).
SELECT started_at, now()::timestamptz AS db_now
FROM backup_runs
WHERE kind = sqlc.arg(kind)::text
  AND outcome = 'succeeded'
  AND location = sqlc.arg(location)::text
  AND started_at <= now()
ORDER BY started_at DESC
LIMIT 1;

-- name: ListRunningBackupsAt :many
-- Backups at this location still marked running. Read only while holding the
-- backup lock, when no replica can be making one (#3323).
SELECT *
FROM backup_runs
WHERE kind = 'backup' AND outcome = 'running' AND location = sqlc.arg(location)::text;
