-- Slice 439 — evidence-staleness rollup producer queries.
--
-- The rollup job (internal/staleness) reads the slice-016 freshness read
-- model per tenant, classifies each control's evidence into stale /
-- approaching / fresh bands (eval.FreshnessMaxAge owns the threshold), and
-- writes `evidence.staleness` notifications into the slice-029 notifications
-- store — one per-control alert on a threshold crossing, plus a weekly digest.
--
-- staleness_rollup_log dedup keys (#3306):
--   'alert:bundle:<bundle_id>' the recipient has been told this control is
--                        stale, whichever version; deleted once it is
--                        fresh again.
--   'alert:baseline'     the recipient's first run is behind them.
--   'digest:<YYYY-Www>'  that week's digest is settled.
--
-- All queries are tenant-scoped via the leading tenant_id; RLS under FORCE is
-- the defense-in-depth boundary and the WHERE clause is the primary
-- correctness guarantee (canvas invariant #6). The cross-tenant leak
-- (threat-model I) is structurally prevented: the recipient enumeration runs
-- under the per-tenant GUC, and the dedup claim's WITH CHECK rejects a
-- tenant_id that does not match the GUC.

-- name: ListActiveUsersForTenant :many
-- Recipient enumeration for the staleness rollup: every ACTIVE user of the
-- tenant in ctx. Runs under the per-tenant GUC (RLS-scoped) — it returns ONLY
-- this tenant's users, so the rollup can never address a Tenant B user from a
-- Tenant A pass (threat-model I). Returns id + email; the rollup uses id as
-- the slice-029 recipient_user_id (TEXT). Ordered by id for deterministic
-- delivery + stable tests.
SELECT id, email
FROM users
WHERE tenant_id = $1
  AND status = 'active'
ORDER BY id ASC;

-- name: ClaimStalenessRollup :one
-- Idempotency claim (AC-5 / AC-12 / threat-model T). Insert one delivery-claim
-- row for (tenant, recipient, dedup_key). ON CONFLICT DO NOTHING means a
-- re-run for the same logical event returns NO row — the caller skips the
-- notification write (no duplicate alert, no double-delivered digest). The
-- WITH CHECK on tenant_write rejects a tenant_id that does not match the GUC,
-- so a mis-scoped write fails closed rather than landing in another tenant.
INSERT INTO staleness_rollup_log (
    id, tenant_id, recipient_user_id, kind, dedup_key, notification_id
)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (tenant_id, recipient_user_id, dedup_key) DO NOTHING
RETURNING id;

-- name: GetStalenessRollupClaim :one
-- Single-claim lookup by dedup key — used by tests + idempotency assertions.
SELECT *
FROM staleness_rollup_log
WHERE tenant_id         = $1
  AND recipient_user_id = $2
  AND dedup_key         = $3;

-- name: CountStalenessRollupClaims :one
-- Count claims for a recipient (tests assert no duplicate rows after a re-run).
SELECT COUNT(*) AS claim_count
FROM staleness_rollup_log
WHERE tenant_id         = $1
  AND recipient_user_id = $2;

-- name: ReleaseStalenessAlertClaims :exec
-- A control that is fresh again may alert again: drop every recipient's claim
-- on it. The keys are 'alert:bundle:<bundle_id>'.
DELETE FROM staleness_rollup_log
WHERE tenant_id = $1
  AND kind      = 'staleness_alert'
  AND dedup_key = ANY(sqlc.arg(dedup_keys)::text[]);

-- name: ListStalenessControls :many
-- The rollup's freshness read: one row per ACTIVE control version. A version
-- with no read-model row (uploaded or imported since the last refresh) is
-- stale (#3321); has_row is false for it, and it is not alerted until a
-- refresh has looked for its evidence. A superseded version's row is never refreshed again, so it
-- says nothing about the control today. No rows at all until the tenant has a
-- read-model row of any version: the read model is not populated yet.
-- earlier_had_evidence reports whether any other version in the bundle had
-- evidence: a new version starts with none.
SELECT c.id AS control_id,
       c.bundle_id,
       COALESCE(ef.freshness_class, c.freshness_class, '')::text AS freshness_class,
       ef.valid_until,
       (ef.control_id IS NOT NULL)::boolean AS has_row,
       COALESCE(ef.is_stale, TRUE)::boolean AS is_stale,
       EXISTS (
           SELECT 1
           FROM controls p
           JOIN evidence_freshness pf
             ON pf.tenant_id = p.tenant_id AND pf.control_id = p.id
           WHERE p.tenant_id = c.tenant_id
             AND p.bundle_id = c.bundle_id
             AND p.id <> c.id
             AND pf.latest_observed_at IS NOT NULL
       ) AS earlier_had_evidence
FROM controls c
LEFT JOIN evidence_freshness ef
  ON ef.tenant_id = c.tenant_id AND ef.control_id = c.id
WHERE c.tenant_id = $1
  AND c.superseded_by IS NULL
  AND EXISTS (SELECT 1 FROM evidence_freshness x WHERE x.tenant_id = $1)
ORDER BY COALESCE(ef.freshness_class, c.freshness_class) NULLS LAST, c.id;
