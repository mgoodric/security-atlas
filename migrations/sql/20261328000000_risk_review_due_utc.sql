-- #3261: compute the default review_due_at in UTC.
--
-- Adding days to a TIMESTAMPTZ keeps the session TimeZone's wall clock, so on
-- a server whose TimeZone observes daylight saving, a period that crossed a
-- change was an hour short or long and could fall on the neighbouring UTC day.
-- The register reads review_due_at as a UTC calendar day.
--
-- Stored values are left as they are: a defaulted date cannot be told from one
-- a user chose.
CREATE OR REPLACE FUNCTION risks_review_due_default()
RETURNS TRIGGER AS $$
DECLARE
    v_days INTEGER;
BEGIN
    IF NEW.review_due_at IS NULL THEN
        SELECT risk_review_cadence_days INTO v_days
        FROM tenants
        WHERE id = NEW.tenant_id;
        NEW.review_due_at :=
            (NEW.created_at AT TIME ZONE 'UTC' + make_interval(days => COALESCE(v_days, 365)))
            AT TIME ZONE 'UTC';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
