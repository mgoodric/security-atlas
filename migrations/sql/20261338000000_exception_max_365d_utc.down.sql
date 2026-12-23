-- #3278 down: restore the session-zone CHECK. NOT VALID, so that rows which
-- pass the UTC cap but not the restored one cannot block the rollback.

DROP TRIGGER IF EXISTS exceptions_max_365d ON exceptions;
DROP FUNCTION IF EXISTS exceptions_max_365d_guard();

ALTER TABLE exceptions
    ADD CONSTRAINT exceptions_max_365d
    CHECK (expires_at <= requested_at + INTERVAL '365 days') NOT VALID;
