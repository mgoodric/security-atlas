-- Reverse of 20261326000000_risk_review_due_utc.sql: the #2059 function body.
CREATE OR REPLACE FUNCTION risks_review_due_default()
RETURNS TRIGGER AS $$
DECLARE
    v_days INTEGER;
BEGIN
    IF NEW.review_due_at IS NULL THEN
        SELECT risk_review_cadence_days INTO v_days
        FROM tenants
        WHERE id = NEW.tenant_id;
        NEW.review_due_at := NEW.created_at + make_interval(days => COALESCE(v_days, 365));
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
