-- Slice 144 — tenant identity queries.
--
-- The `tenants` table was added in slice 144 (migration
-- 20260521010000_tenants_rename.sql); see that header for the
-- design rationale. These queries are the read + rename surface.
--
-- All queries run under `tenancy.ApplyTenant` as `atlas_app`.
-- Postgres RLS on the table enforces "caller can only touch their
-- own row" — the slice-002 four-policy pattern. The handler's OPA
-- gate (admin or super_admin) is the second leg.

-- name: GetTenantByID :one
-- Read a single tenant row by id under the caller's tenant context.
-- Returns ErrNoRows when the caller's tenant_id GUC does not match
-- the requested id (RLS filters the row out).
SELECT
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at
FROM tenants
WHERE id = $1;

-- name: LockTenant :one
-- Lock the caller-tenant's row for the rest of the transaction, so a value
-- read next is the one an update replaces. NO KEY UPDATE leaves foreign-key
-- inserts into other tables unblocked.
SELECT id
FROM tenants
WHERE id = $1
FOR NO KEY UPDATE;

-- name: GetTenantBundleGateMode :one
-- Slice 608: read the caller-tenant's control-bundle upload gate policy.
-- RLS scopes the row to the current tenant; the WHERE clause exists only so
-- the query returns at most one row. Returns ErrNoRows when no tenants row
-- exists for the caller (e.g. a bare-UUID tenant that predates slice 144) —
-- the resolver maps that absence to the 'strict' default.
SELECT bundle_gate_mode
FROM tenants
WHERE id = $1;

-- name: GetTenantVendorInitialReviewDays :one
-- #2061: the caller-tenant's vendor initial-review window in days. RLS scopes
-- the row to the current tenant. Returns ErrNoRows when no tenants row exists
-- (bare-UUID tenant); the vendor store maps that to the 30-day default, the
-- same COALESCE the vendor overdue queries use.
SELECT vendor_initial_review_days
FROM tenants
WHERE id = $1;

-- name: UpdateTenantName :one
-- Update a tenant's name. RLS gates this to the caller's own row.
-- Returns the post-update row so the handler can emit the new value
-- on the wire (and serialize before/after for the audit log).
--
-- The case-insensitive UNIQUE expression index on LOWER(name) raises
-- `unique_violation` on duplicate; the handler maps to 409.
UPDATE tenants
SET name = $2
WHERE id = $1
RETURNING
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at;

-- name: UpdateTenantBundleGateMode :one
-- Slice 608: set the caller-tenant's control-bundle upload gate policy.
-- RLS gates this to the caller's own row. The CHECK constraint
-- `tenants_bundle_gate_mode_chk` rejects an out-of-enum value at the DB
-- layer (defense in depth atop the handler's allow-list).
UPDATE tenants
SET bundle_gate_mode = $2
WHERE id = $1
RETURNING
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at;

-- name: UpdateTenantRiskReviewCadence :one
-- #2059: set the caller-tenant's risk review cadence in days. RLS gates this
-- to the caller's own row; `tenants_risk_review_cadence_days_chk` bounds it
-- to 1..3650 (defense in depth atop the handler's check). Existing risks keep
-- their review dates: the cadence is read only when a risk is inserted.
UPDATE tenants
SET risk_review_cadence_days = $2
WHERE id = $1
RETURNING
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at;

-- name: GetTenantAllowSelfApproval :one
-- #2101: the caller-tenant's Allow self-approval setting. RLS scopes the row
-- to the current tenant. Returns ErrNoRows when no tenants row exists
-- (bare-UUID tenant); approval.AllowSelf maps that to the default, off.
SELECT allow_self_approval
FROM tenants
WHERE id = $1;

-- name: UpdateTenantAllowSelfApproval :one
-- #2101: turn the caller-tenant's Allow self-approval on or off. RLS gates
-- this to the caller's own row; the handler gates it to admins and writes
-- the me_audit_log row in the same transaction.
UPDATE tenants
SET allow_self_approval = $2
WHERE id = $1
RETURNING
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at;

-- name: UpdateTenantVendorInitialReviewDays :one
-- #2201: set the caller-tenant's vendor initial-review window in days. RLS
-- gates this to the caller's own row; `tenants_vendor_initial_review_days_chk`
-- bounds it to 1..365 (defense in depth atop the handler's check). The window
-- is read whenever a never-reviewed vendor is read, so a change moves the
-- first review date of every vendor that has not been reviewed yet.
UPDATE tenants
SET vendor_initial_review_days = $2
WHERE id = $1
RETURNING
    id,
    name,
    is_bootstrap_tenant,
    bundle_gate_mode,
    risk_review_cadence_days,
    allow_self_approval,
    vendor_initial_review_days,
    created_at,
    updated_at;
