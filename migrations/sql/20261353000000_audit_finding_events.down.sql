-- Reverse #3385: drops every recorded rating and close.
DROP TABLE IF EXISTS audit_finding_events;
DROP FUNCTION IF EXISTS audit_finding_events_target();
