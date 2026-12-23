-- #3278: count the exception 365-day cap without the session TimeZone.
--
-- `requested_at + INTERVAL '365 days'` on a TIMESTAMPTZ keeps the session
-- zone's wall clock, so on a server whose TimeZone observes daylight saving
-- the cap could be 8759 or 8761 hours. The application counts 8760
-- (exception.MaxLifetime). 8760 hours is 365 days in UTC.
--
-- The CHECK becomes a trigger so that rows already stored cannot block this
-- upgrade. A row the old CHECK admitted can be an hour over the cap in UTC.
-- A re-added CHECK would fail to validate it; a NOT VALID CHECK would still
-- be applied to every later UPDATE, so that row could never be revoked or
-- expired. The trigger applies the cap when a row is inserted, or when
-- expires_at or requested_at changes. Stored dates are not rewritten.
--
-- The error keeps SQLSTATE 23514 and the constraint name exceptions_max_365d.

DO $$
DECLARE
    v_over BIGINT;
BEGIN
    SELECT count(*) INTO v_over
    FROM exceptions
    WHERE expires_at > requested_at + INTERVAL '8760 hours';
    IF v_over > 0 THEN
        RAISE WARNING 'exceptions: % row(s) expire more than 365 days (UTC) after the request; their dates are left as stored', v_over;
    END IF;
END $$;

ALTER TABLE exceptions DROP CONSTRAINT exceptions_max_365d;

CREATE OR REPLACE FUNCTION exceptions_max_365d_guard()
RETURNS TRIGGER AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND NEW.expires_at IS NOT DISTINCT FROM OLD.expires_at
       AND NEW.requested_at IS NOT DISTINCT FROM OLD.requested_at THEN
        RETURN NEW;
    END IF;
    IF NEW.expires_at > NEW.requested_at + INTERVAL '8760 hours' THEN
        RAISE EXCEPTION 'exception expires more than 365 days after it was requested'
            USING ERRCODE = 'check_violation',
                  CONSTRAINT = 'exceptions_max_365d',
                  TABLE = 'exceptions';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER exceptions_max_365d
    BEFORE INSERT OR UPDATE ON exceptions
    FOR EACH ROW EXECUTE FUNCTION exceptions_max_365d_guard();
