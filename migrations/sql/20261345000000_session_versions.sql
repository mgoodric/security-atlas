-- security-atlas#3285 (ADR-0030): end sessions by version, not by time.
--
-- #3226 refused a token issued at or before user_session_cutoffs.not_before.
-- A sign-in that passed its checks before a reset committed, but signed its
-- token in a later second, got through, and the comparison depended on the
-- clock of whichever host ran the reset.
--
-- Each user now has a session version that every password change or reset
-- increments. A sign-in records the version it was checked against, on the
-- session row, the authorization code, the device approval and the token. A
-- token with an older version than the user's is refused. No row means
-- version 0. not_before stays as a record of when, and nothing compares it.
--
-- Existing cutoff rows take version 1, so anyone who changed or reset a
-- password before this migration signs in once more.

ALTER TABLE user_session_cutoffs
    ADD COLUMN version BIGINT NOT NULL DEFAULT 1;

ALTER TABLE sessions
    ADD COLUMN session_version BIGINT NOT NULL DEFAULT 0;
