-- Down for security-atlas#3285. Going back restores the time-based cutoff,
-- which reads not_before; every reset wrote it, so ended tokens stay ended.

ALTER TABLE sessions DROP COLUMN IF EXISTS session_version;
ALTER TABLE user_session_cutoffs DROP COLUMN IF EXISTS version;
