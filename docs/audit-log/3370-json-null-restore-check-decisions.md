# 3370: JSON null in `me_audit_log.before`

- detection_tier_actual: integration
- detection_tier_target: integration

## Already fixed

The dump side was wrong: it wrote a stored JSON `null` as SQL `NULL`. #3376
dumps `json` and `jsonb` as text, and `TestDumpKeepsJSONValues` covers it. The
reproduction before and after #3376 is on #3370.

## D1: the metric-target writer is left as it is

`PUT /v1/metrics/{id}/target` stores `before` as JSON `null` the first time.
`before` is `NOT NULL`, so SQL `NULL` was never meant, and
`20261269000000_metric_target_audit.sql` documents the JSON `null`. Changing it
to `{}` would leave old and new rows saying the same thing two ways. Stored rows
are not rewritten.

## Other writers

Checked by reading the code: no other `me_audit_log` writer was found that
stores a top-level JSON `null` in `before` or `after`. The others pass `{}`,
struct values or maps.
