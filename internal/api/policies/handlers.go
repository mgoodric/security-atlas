// Package policies serves the slice-022 HTTP API for the policy library.
// Routes (registered onto the platform root router by
// internal/api/httpserver.go):
//
//	POST   /v1/policies                            create draft (AC-1)
//	GET    /v1/policies                            list (optional ?status= and ?review= filters)
//	GET    /v1/policies/{id}                       get one (optional ?versions=true for chain)
//	PATCH  /v1/policies/{id}/submit                draft -> under_review
//	PATCH  /v1/policies/{id}/approve               under_review -> approved (AC-4)
//	POST   /v1/policies/{id}/publish               approved -> published (AC-1 versioned row + AC-7 orphan block)
//	PATCH  /v1/policies/{id}/review-date           change a published policy's next_review_at (#1806)
//	DELETE /v1/policies/{id}                       discard a draft, audit-logged (#1987)
//	PATCH  /v1/policies/{id}/controls              replace a synced policy's control links, audit-logged (#2852)
//	GET    /v1/policies/{id}/pdf                   PDF render via chromedp (AC-5)
//	POST   /v1/admin/policies/import               import a policy library with its history (#1747, import.go)
//
// All handlers run with the tenant set by upstream auth middleware (slice
// 033 tenancy.Middleware). The store opens its own transaction per call
// and applies the tenant GUC.
//
// Approver-role gate: PATCH approve, POST publish and PATCH review-date
// require authz.IsTenantApprover (admin or grc_engineer, by flag or live
// tenant role, #2428). Publish is gated because it
// creates an audit-binding artifact; defense in depth.
package policies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/pdfrender"
	"github.com/mgoodric/security-atlas/internal/policy"
	policypdf "github.com/mgoodric/security-atlas/internal/policy/pdf"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Handler bundles the slice-022 routes over a single policy.Store.
//
// Slice 107: when `?include=ack_rate` is set on GET /v1/policies, the
// ListPolicies handler runs ONE joined query (CountFreshAcks-style
// numerator + CountRequiredRoleUsers-style denominator) against the
// pool. That path requires a transaction with the `app.current_tenant`
// GUC set via `tenancy.ApplyTenant`. The handler holds a *pgxpool.Pool
// for that case; the existing non-`?include=` paths continue through
// the pre-bound store. Mirrors the slice 104 anchors NewWithPool shape.
type Handler struct {
	store *policy.Store
	pool  *pgxpool.Pool
	// renderPDF is injectable for tests so we don't need a real Chrome
	// in unit-only servers. Production wires policypdf.Render.
	renderPDF func(ctx context.Context, doc policypdf.Doc) ([]byte, error)
}

// New constructs a Handler wired to the production PDF renderer.
//
// Backwards-compatible: callers that do not need the slice-107 joined
// ack-rate path can still pass only the store (pool=nil); the
// `?include=ack_rate` query parameter will then respond 500 with a
// clear "pool not wired" error. Production wiring
// (internal/api/httpserver.go) uses NewWithPool.
func New(store *policy.Store) *Handler {
	return &Handler{store: store, renderPDF: policypdf.Render}
}

// NewWithPool is the slice-107 constructor. The pool is used ONLY for
// the `?include=ack_rate` path's tenant-GUC-bearing transaction; every
// other read continues through the store.
func NewWithPool(store *policy.Store, pool *pgxpool.Pool) *Handler {
	return &Handler{store: store, pool: pool, renderPDF: policypdf.Render}
}

// WithRenderer overrides the PDF render function. Tests use this to inject
// a fake; production never calls it.
func (h *Handler) WithRenderer(fn func(ctx context.Context, doc policypdf.Doc) ([]byte, error)) *Handler {
	h.renderPDF = fn
	return h
}

// ----- wire shapes -----

type createReq struct {
	Title                       string   `json:"title"`
	Version                     string   `json:"version"`
	BodyMd                      string   `json:"body_md"`
	OwnerRole                   string   `json:"owner_role"`
	ApproverRole                string   `json:"approver_role"`
	LinkedControlIDs            []string `json:"linked_control_ids"`
	AcknowledgmentRequiredRoles []string `json:"acknowledgment_required_roles"`
	SourceAttribution           string   `json:"source_attribution,omitempty"`
	// PredecessorID makes this draft the next version of a published
	// policy (#1747): it publishes through the normal workflow and
	// supersedes the predecessor.
	PredecessorID string `json:"predecessor_id,omitempty"`
}

type publishReq struct {
	NewVersion    string  `json:"new_version"`
	EffectiveDate *string `json:"effective_date,omitempty"` // YYYY-MM-DD
	// NextReviewAt is the published version's review date (#1806):
	// YYYY-MM-DD or RFC 3339. Omitted publishes with none.
	NextReviewAt *string `json:"next_review_at,omitempty"`
}

// reviewDateReq is the PATCH /v1/policies/{id}/review-date body. The key
// is required; null clears the review date.
type reviewDateReq struct {
	NextReviewAt json.RawMessage `json:"next_review_at"`
}

// policyAckRateCellWire is the per-policy ack-rate rollup the
// `?include=ack_rate` extension attaches to each row. The field names
// mirror the slice-023 `rateResponse` (internal/api/policyacks/handlers.go)
// minus the `window_seconds` field — the list view doesn't need it (the
// per-policy detail page surfaces it via /v1/policies/{id}/acknowledgment-rate).
type policyAckRateCellWire struct {
	Numerator   int64    `json:"numerator"`
	Denominator int64    `json:"denominator"`
	Percent     *float64 `json:"percent"`
}

// policyWithAckRateWire is the JSON shape returned when ?include=ack_rate
// is set on GET /v1/policies. `AckRate` is nil for non-published rows
// (the SQL CASE returns NULL on those branches).
type policyWithAckRateWire struct {
	policyWire
	AckRate *policyAckRateCellWire `json:"ack_rate"`
}

type policyWire struct {
	ID                          string     `json:"id"`
	PredecessorID               *string    `json:"predecessor_id,omitempty"`
	Title                       string     `json:"title"`
	Version                     string     `json:"version"`
	EffectiveDate               *string    `json:"effective_date,omitempty"`
	BodyMd                      string     `json:"body_md"`
	OwnerRole                   string     `json:"owner_role"`
	ApproverRole                string     `json:"approver_role"`
	LinkedControlIDs            []string   `json:"linked_control_ids"`
	AcknowledgmentRequiredRoles []string   `json:"acknowledgment_required_roles"`
	Status                      string     `json:"status"`
	SourceAttribution           string     `json:"source_attribution"`
	CreatedBy                   string     `json:"created_by"`
	SubmittedAt                 *time.Time `json:"submitted_at,omitempty"`
	SubmittedBy                 *string    `json:"submitted_by,omitempty"`
	ApprovedAt                  *time.Time `json:"approved_at,omitempty"`
	ApprovedBy                  *string    `json:"approved_by,omitempty"`
	// SelfApproved marks a policy its submitter approved under the
	// organisation's Allow self-approval setting (#2101).
	SelfApproved bool       `json:"self_approved"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	PublishedBy  *string    `json:"published_by,omitempty"`
	SupersededAt *time.Time `json:"superseded_at,omitempty"`
	NextReviewAt *time.Time `json:"next_review_at,omitempty"`
	// ReviewStatus is overdue / due-soon / upcoming for a published
	// policy with a review date, computed at response time (#1806).
	ReviewStatus string `json:"review_status,omitempty"`
	// Import fields (#1747): set only when source_attribution is
	// "imported". historical_approver_name is free text, never a
	// credential id; approved_by stays empty on imported rows.
	Imported               bool       `json:"imported"`
	HistoricalApproverName *string    `json:"historical_approver_name,omitempty"`
	HistoricalApprovedAt   *string    `json:"historical_approved_at,omitempty"` // YYYY-MM-DD
	SourceURL              *string    `json:"source_url,omitempty"`
	ImportedBy             *string    `json:"imported_by,omitempty"`
	ImportedAt             *time.Time `json:"imported_at,omitempty"`
	// SyncDrift is set on a synced policy whose page body changed without
	// a version bump (#2851); absent when the policy is in step.
	SyncDrift *policySyncDriftWire `json:"sync_drift,omitempty"`
	// SyncPropertyDrift is set on a synced policy whose page properties
	// changed without a version bump (#2877); absent when they match.
	// Independent of SyncDrift.
	SyncPropertyDrift *policySyncPropertyDriftWire `json:"sync_property_drift,omitempty"`
	// SyncMissingSince is set on a synced policy whose page a sync run
	// found absent (#2853): it lost its label or was deleted. The policy
	// stays in force.
	SyncMissingSince *time.Time `json:"sync_missing_since,omitempty"`
	// SyncUnreadable is set on a synced policy whose page the latest sync
	// run carried as unreadable (#3000): still in its source, but its body
	// could not be read. The policy is unchanged and stays in force.
	SyncUnreadable *policySyncUnreadableWire `json:"sync_unreadable,omitempty"`
	// SyncSource names the system a synced policy comes from
	// ("Confluence", "SharePoint"), read from its sync site (#2837).
	// Absent on any other policy.
	SyncSource string    `json:"sync_source,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Warnings   []string  `json:"warnings,omitempty"`
}

// policySyncUnreadableWire is a synced policy's unreadable state (#3000):
// when a sync run first carried its page unreadable, and the pusher's
// reason from the latest run.
type policySyncUnreadableWire struct {
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"`
}

func syncUnreadableWire(at *time.Time, reason *string) *policySyncUnreadableWire {
	if at == nil || reason == nil {
		return nil
	}
	return &policySyncUnreadableWire{Since: *at, Reason: *reason}
}

// policySyncDriftWire is a synced policy's drift (#2851): when a sync run
// first saw the page body differ from the published version, and the hex
// sha256 of the body the page holds now.
type policySyncDriftWire struct {
	DetectedAt       time.Time `json:"detected_at"`
	SourceBodySHA256 string    `json:"source_body_sha256"`
}

func syncDriftWire(at *time.Time, hash *string) *policySyncDriftWire {
	if at == nil || hash == nil {
		return nil
	}
	return &policySyncDriftWire{DetectedAt: *at, SourceBodySHA256: *hash}
}

// policySyncPropertyDriftWire is a synced policy's property drift
// (#2877): when a sync run first saw a page property differ from the
// published version, and the page property names that differ now.
type policySyncPropertyDriftWire struct {
	DetectedAt time.Time `json:"detected_at"`
	Keys       []string  `json:"keys"`
}

func syncPropertyDriftWire(at *time.Time, keys []string) *policySyncPropertyDriftWire {
	if at == nil || len(keys) == 0 {
		return nil
	}
	return &policySyncPropertyDriftWire{DetectedAt: *at, Keys: keys}
}

// CreatePolicy handles POST /v1/policies (AC-1 part A).
func (h *Handler) CreatePolicy(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	// Defense in depth: OPA admits only admin and grc_engineer here (#2664).
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin or grc_engineer role required")
		return
	}
	var req createReq
	if !decodePolicyBody(w, r, &req) {
		return
	}
	linkedIDs, err := parseUUIDs(req.LinkedControlIDs)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "linked_control_ids contains invalid UUID: "+err.Error())
		return
	}
	ackRoles := req.AcknowledgmentRequiredRoles
	if ackRoles == nil {
		ackRoles = []string{}
	}
	if err := validateAudience(ackRoles, nil); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	var predecessor *uuid.UUID
	if s := strings.TrimSpace(req.PredecessorID); s != "" {
		u, err := uuid.Parse(s)
		if err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "predecessor_id must be a UUID")
			return
		}
		predecessor = &u
	}
	created, err := h.store.Create(ctx, policy.CreateInput{
		Title:                       req.Title,
		Version:                     req.Version,
		BodyMd:                      req.BodyMd,
		OwnerRole:                   req.OwnerRole,
		ApproverRole:                req.ApproverRole,
		LinkedControlIDs:            linkedIDs,
		AcknowledgmentRequiredRoles: ackRoles,
		SourceAttribution:           req.SourceAttribution,
		CreatedBy:                   cred.ID,
		Editor:                      actorOf(cred),
		PredecessorID:               predecessor,
	})
	if err != nil {
		h.writeCreateErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{"policy": wireFromPolicy(created)})
}

// ListPolicies handles GET /v1/policies?status=...
//
// Slice 107 — `?include=ack_rate` (additive): when set, the response
// shape becomes `{ policies: [{ ...policyWire, ack_rate: cell | null }],
// count }`. The ack_rate column is computed by a single SQL query with
// correlated subqueries — there is NO per-policy loop calling
// AckStore.Rate (slice 107 P0 anti-criterion ISC-A1). The math is
// identical to the per-policy GET /v1/policies/{id}/acknowledgment-rate
// path: both call into the same SQL predicates that
// CountFreshAcksForVersion + CountRequiredRoleUsersForVersion express
// (slice 107 ISC-A4). Non-published rows return `ack_rate: null`
// (CASE WHEN status='published' in SQL produces NULL otherwise).
//
// Unknown `include` values are silently ignored (slice 094 precedent —
// additive query params are not errors).
func (h *Handler) ListPolicies(w http.ResponseWriter, r *http.Request) {
	ctx, _, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	reviewFilter := strings.TrimSpace(r.URL.Query().Get("review"))
	if !validReviewFilter(reviewFilter) {
		httpresp.WriteError(w, http.StatusBadRequest, "review must be one of overdue, due-soon, upcoming")
		return
	}
	if includesAckRate(r) {
		rows, err := h.listPoliciesWithAckRate(ctx, statusFilter)
		if err != nil {
			httperr.WriteInternal(w, r, "list policies (with ack_rate)", err)
			return
		}
		out := make([]policyWithAckRateWire, 0, len(rows))
		for _, p := range rows {
			if reviewFilter == "" || p.ReviewStatus == reviewFilter {
				out = append(out, p)
			}
		}
		httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policies": out, "count": len(out)})
		return
	}
	filter := policy.ListFilter{Status: statusFilter}
	rows, err := h.store.List(ctx, filter)
	if err != nil {
		httperr.WriteInternal(w, r, "list policies", err)
		return
	}
	out := make([]policyWire, 0, len(rows))
	for _, p := range rows {
		wire := wireFromPolicy(p)
		if reviewFilter == "" || wire.ReviewStatus == reviewFilter {
			out = append(out, wire)
		}
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policies": out, "count": len(out)})
}

// listPoliciesWithAckRate is the slice-107 `?include=ack_rate` path.
// One SQL round-trip — the handler MUST NOT call AckStore.Rate in a
// loop (anti-criterion ISC-A1).
func (h *Handler) listPoliciesWithAckRate(ctx context.Context, statusFilter string) ([]policyWithAckRateWire, error) {
	if h.pool == nil {
		return nil, fmt.Errorf("policies: pool not wired; ?include=ack_rate requires NewWithPool")
	}
	if _, err := tenancy.TenantFromContext(ctx); err != nil {
		return nil, err
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("policies: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return nil, err
	}
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return nil, err
	}
	tenantID, err := uuid.Parse(tenantStr)
	if err != nil {
		return nil, fmt.Errorf("policies: parse tenant id: %w", err)
	}
	cutoff := time.Now().UTC().Add(-policy.AcknowledgmentFreshness)
	q := dbx.New(tx)
	rows, err := q.ListPoliciesWithAckRate(ctx, dbx.ListPoliciesWithAckRateParams{
		TenantID:        pgtype.UUID{Bytes: tenantID, Valid: true},
		FreshnessCutoff: pgtype.Timestamptz{Time: cutoff, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("policies: list with ack_rate: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("policies: commit tx: %w", err)
	}
	out := make([]policyWithAckRateWire, 0, len(rows))
	for _, r := range rows {
		if statusFilter != "" && r.Status != statusFilter {
			continue
		}
		out = append(out, wireFromAckRateRow(r))
	}
	return out, nil
}

// validReviewFilter reports whether v is an accepted ?review= value. Empty
// means no filter. Unlike ?status=, an unknown value is refused: silently
// returning every policy for a mistyped "overdue" would read as "none are
// overdue".
func validReviewFilter(v string) bool {
	switch v {
	case "", policy.ReviewOverdue, policy.ReviewDueSoon, policy.ReviewUpcoming:
		return true
	}
	return false
}

// parseReviewDate accepts a review date as YYYY-MM-DD (midnight UTC) or
// RFC 3339.
func parseReviewDate(s string) (time.Time, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, errors.New("next_review_at must be YYYY-MM-DD or RFC 3339")
	}
	return t.UTC(), nil
}

// includesAckRate returns true when the request asked for the joined
// ack-rate column via `?include=ack_rate`. Mirrors slice 104's
// `includesState` — accepts plain `ack_rate`, CSV
// (`?include=ack_rate,state`), and repeated query params
// (`?include=ack_rate&include=other`). Trims whitespace. Unknown tokens
// are silently ignored — they are NOT errors (slice 094 calendar
// precedent: additive query params don't break the caller).
func includesAckRate(r *http.Request) bool {
	for _, v := range r.URL.Query()["include"] {
		for _, tok := range strings.Split(v, ",") {
			if strings.TrimSpace(tok) == "ack_rate" {
				return true
			}
		}
	}
	return false
}

// wireFromAckRateRow converts the sqlc-generated joined row into the
// wire shape. The ack-rate cell is nil when the SQL CASE returned NULL
// (status != 'published'); otherwise the numerator + denominator are
// populated and `percent` is computed (or nil if denominator is zero,
// matching the slice-023 rateResponse semantic).
func wireFromAckRateRow(r dbx.ListPoliciesWithAckRateRow) policyWithAckRateWire {
	base := wireFromAckRateBaseColumns(r)
	out := policyWithAckRateWire{policyWire: base}
	// Both columns are NULL together — the slice-159 CTE-with-LEFT-JOIN
	// restructure ensures `ack_cells` only carries rows whose policy is
	// `status = 'published'`; the LEFT JOIN to the outer policy list
	// produces NULL for both columns on non-published policies. sqlc
	// v1.31.1 emits `*int64` (nil = NULL) under
	// `emit_pointers_for_null_types: true`. The wire shape
	// (`ack_rate: null` vs populated cell) is unchanged from slice 107.
	if r.AckDenominator != nil && r.AckNumerator != nil {
		cell := &policyAckRateCellWire{
			Numerator:   *r.AckNumerator,
			Denominator: *r.AckDenominator,
		}
		if cell.Denominator > 0 {
			pct := (float64(cell.Numerator) / float64(cell.Denominator)) * 100.0
			cell.Percent = &pct
		}
		out.AckRate = cell
	}
	return out
}

// wireFromAckRateBaseColumns builds the policyWire portion of the
// joined row. Mirrors wireFromPolicy on the dbx-row column set so the
// joined shape stays byte-compatible with the omitted-include shape
// (anti-criterion ISC-A2: additive only).
func wireFromAckRateBaseColumns(r dbx.ListPoliciesWithAckRateRow) policyWire {
	id := uuid.UUID(r.ID.Bytes).String()
	out := policyWire{
		ID:                          id,
		Title:                       r.Title,
		Version:                     r.Version,
		BodyMd:                      r.BodyMd,
		OwnerRole:                   r.OwnerRole,
		ApproverRole:                r.ApproverRole,
		LinkedControlIDs:            pgUUIDsToStrings(r.LinkedControlIds),
		AcknowledgmentRequiredRoles: append([]string{}, r.AcknowledgmentRequiredRoles...),
		Status:                      r.Status,
		SourceAttribution:           r.SourceAttribution,
		CreatedBy:                   r.CreatedBy,
		SubmittedAt:                 timestamptzPtr(r.SubmittedAt),
		SubmittedBy:                 r.SubmittedBy,
		ApprovedAt:                  timestamptzPtr(r.ApprovedAt),
		ApprovedBy:                  r.ApprovedBy,
		SelfApproved:                r.SelfApproved,
		PublishedAt:                 timestamptzPtr(r.PublishedAt),
		PublishedBy:                 r.PublishedBy,
		SupersededAt:                timestamptzPtr(r.SupersededAt),
		NextReviewAt:                timestamptzPtr(r.NextReviewAt),
		ReviewStatus:                policy.ReviewStatusOf(r.Status, timestamptzPtr(r.NextReviewAt), time.Now()),
		Imported:                    r.SourceAttribution == policy.SourceImported,
		HistoricalApproverName:      r.HistoricalApproverName,
		SourceURL:                   r.SourceUrl,
		ImportedBy:                  r.ImportedBy,
		ImportedAt:                  timestamptzPtr(r.ImportedAt),
		SyncDrift:                   syncDriftWire(timestamptzPtr(r.SyncDriftDetectedAt), r.SyncDriftBodySha256),
		SyncPropertyDrift:           syncPropertyDriftWire(timestamptzPtr(r.SyncPropertyDriftDetectedAt), r.SyncPropertyDriftKeys),
		SyncMissingSince:            timestamptzPtr(r.SyncMissingSince),
		SyncUnreadable:              syncUnreadableWire(timestamptzPtr(r.SyncUnreadableSince), r.SyncUnreadableReason),
		CreatedAt:                   r.CreatedAt.Time,
		UpdatedAt:                   r.UpdatedAt.Time,
	}
	if r.HistoricalApprovedAt.Valid {
		s := r.HistoricalApprovedAt.Time.Format("2006-01-02")
		out.HistoricalApprovedAt = &s
	}
	if r.PredecessorID.Valid {
		s := uuid.UUID(r.PredecessorID.Bytes).String()
		out.PredecessorID = &s
	}
	if r.EffectiveDate.Valid {
		s := r.EffectiveDate.Time.Format("2006-01-02")
		out.EffectiveDate = &s
	}
	// AC-7: surface the orphan_policy warning when the row has zero
	// linked controls (parity with wireFromPolicy).
	if len(r.LinkedControlIds) == 0 {
		out.Warnings = append(out.Warnings, policy.WarningOrphanPolicy)
	}
	return out
}

func pgUUIDsToStrings(us []pgtype.UUID) []string {
	out := make([]string, 0, len(us))
	for _, u := range us {
		if !u.Valid {
			continue
		}
		out = append(out, uuid.UUID(u.Bytes).String())
	}
	return out
}

func timestamptzPtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// GetPolicy handles GET /v1/policies/{id}?versions=true.
func (h *Handler) GetPolicy(w http.ResponseWriter, r *http.Request) {
	ctx, _, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	if r.URL.Query().Get("versions") == "true" {
		chain, err := h.store.VersionChain(ctx, id)
		if err != nil {
			httperr.WriteInternal(w, r, "version chain", err)
			return
		}
		if len(chain) == 0 {
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
			return
		}
		out := make([]policyWire, len(chain))
		for i, p := range chain {
			out[i] = wireFromPolicy(p)
		}
		httpresp.WriteJSON(w, http.StatusOK, map[string]any{"versions": out, "count": len(out)})
		return
	}
	p, err := h.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, policy.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
			return
		}
		httperr.WriteInternal(w, r, "get policy", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(p)})
}

// Submit handles PATCH /v1/policies/{id}/submit (draft -> under_review).
func (h *Handler) Submit(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	// Defense in depth: OPA admits only admin and grc_engineer here (#2664).
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin or grc_engineer role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	// The submitter is recorded as the person, not the credential, so the
	// approval check (#1807) sees the same person across sessions and keys.
	updated, err := h.store.SubmitForReview(ctx, id, actorOf(cred))
	if err != nil {
		h.writeTransitionErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(updated)})
}

// Approve handles PATCH /v1/policies/{id}/approve (AC-4).
func (h *Handler) Approve(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "approver role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	// Only a person approves (#1807): Approver.UserID is empty for an
	// unbound key, an OAuth client or the bootstrap admin, and the store
	// refuses it.
	approved, err := h.store.Approve(ctx, id, policy.Approver{
		UserID:       credstore.MinterUserID(cred),
		CredentialID: cred.ID,
	})
	if err != nil {
		h.writeTransitionErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(approved)})
}

// Publish handles POST /v1/policies/{id}/publish (AC-1 versioned row,
// AC-7 orphan block). Gated by authz.IsTenantApprover (defense in depth —
// publish is audit-binding).
func (h *Handler) Publish(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "approver role required for publish")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var req publishReq
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if req.NewVersion == "" {
		httpresp.WriteError(w, http.StatusBadRequest, "new_version is required")
		return
	}
	var effective *time.Time
	if req.EffectiveDate != nil && *req.EffectiveDate != "" {
		t, err := time.Parse("2006-01-02", *req.EffectiveDate)
		if err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "effective_date must be YYYY-MM-DD")
			return
		}
		effective = &t
	}
	var nextReview *time.Time
	if req.NextReviewAt != nil && *req.NextReviewAt != "" {
		t, err := parseReviewDate(*req.NextReviewAt)
		if err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		nextReview = &t
	}
	published, err := h.store.Publish(ctx, id, policy.PublishInput{
		NewVersion:    req.NewVersion,
		EffectiveDate: effective,
		PublishedBy:   cred.ID,
		NextReviewAt:  nextReview,
	})
	if err != nil {
		h.writePublishErr(w, r, err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{"policy": wireFromPolicy(published)})
}

// SetReviewDate handles PATCH /v1/policies/{id}/review-date (#1806). It
// changes a published policy's next_review_at in place, without a new
// version, and the store appends a policy_audit_log row naming the caller
// and the before and after dates. Body: {"next_review_at": "YYYY-MM-DD" |
// RFC 3339 | null}; null clears the date. Approver or admin only.
func (h *Handler) SetReviewDate(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "approver role required to change a policy review date")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var req reviewDateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.NextReviewAt) == 0 {
		httpresp.WriteError(w, http.StatusBadRequest, "next_review_at is required (null clears it)")
		return
	}
	var next *time.Time
	if string(req.NextReviewAt) != "null" {
		var raw string
		if err := json.Unmarshal(req.NextReviewAt, &raw); err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "next_review_at must be a string or null")
			return
		}
		t, err := parseReviewDate(raw)
		if err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		next = &t
	}
	updated, err := h.store.SetNextReviewAt(ctx, id, next, actorOf(cred))
	if err != nil {
		if writeManagedBySync(w, err) {
			return
		}
		switch {
		case errors.Is(err, policy.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
		case errors.Is(err, policy.ErrWrongState):
			httpresp.WriteError(w, http.StatusConflict, "only a published policy has a review date to change")
		default:
			httperr.WriteInternal(w, r, "set policy review date", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(updated)})
}

// DiscardDraft handles DELETE /v1/policies/{id} (#1987). It deletes a policy
// only while it is a draft; the store appends a policy_audit_log row naming
// the caller and the discarded title and version. Discarding a next-version
// draft frees its predecessor for a new version. The role is the one that
// edits a draft (create, submit): any credential in the tenant. Published,
// superseded, approved and under-review policies answer 409 and are never
// deleted. 204 on success.
func (h *Handler) DiscardDraft(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	if _, err := h.store.DiscardDraft(ctx, id, actorOf(cred)); err != nil {
		if writeManagedBySync(w, err) {
			return
		}
		switch {
		case errors.Is(err, policy.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
		case errors.Is(err, policy.ErrWrongState):
			httpresp.WriteError(w, http.StatusConflict, "only a draft policy can be discarded; submitted, approved, published and superseded policies are kept")
		default:
			httperr.WriteInternal(w, r, "discard policy draft", err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// updateDraftReq is the PATCH /v1/policies/{id} body: every editable field,
// replaced whole. version and predecessor_id are fixed at create.
type updateDraftReq struct {
	Title                       string   `json:"title"`
	BodyMd                      string   `json:"body_md"`
	OwnerRole                   string   `json:"owner_role"`
	ApproverRole                string   `json:"approver_role"`
	LinkedControlIDs            []string `json:"linked_control_ids"`
	AcknowledgmentRequiredRoles []string `json:"acknowledgment_required_roles"`
}

// UpdateDraft handles PATCH /v1/policies/{id} (#2116). It edits a policy
// only while it is a draft, under the same `write` on `policies` as create
// and discard, which OPA grants to admin and grc_engineer. A policy that
// has left draft answers 409; a published policy changes through a new
// version (predecessor_id). The caller is recorded as an editor of the
// draft, and the approval rule counts every editor as an author (#2446).
func (h *Handler) UpdateDraft(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var req updateDraftReq
	if !decodePolicyBody(w, r, &req) {
		return
	}
	linkedIDs, err := parseUUIDs(req.LinkedControlIDs)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "linked_control_ids contains invalid UUID: "+err.Error())
		return
	}
	// #2524: a free-text audience the draft already carries may stay; a
	// new value must be a role or everyone.
	current, err := h.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, policy.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
			return
		}
		httperr.WriteInternal(w, r, "load policy draft", err)
		return
	}
	if current.SourceAttribution == policy.SourceSynced {
		httpresp.WriteError(w, http.StatusConflict, managedBySyncMsg(current.SyncSource))
		return
	}
	if err := validateAudience(req.AcknowledgmentRequiredRoles, current.AcknowledgmentRequiredRoles); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := h.store.UpdateDraft(ctx, id, policy.UpdateDraftInput{
		Title:                       req.Title,
		BodyMd:                      req.BodyMd,
		OwnerRole:                   req.OwnerRole,
		ApproverRole:                req.ApproverRole,
		LinkedControlIDs:            linkedIDs,
		AcknowledgmentRequiredRoles: req.AcknowledgmentRequiredRoles,
		Editor:                      actorOf(cred),
	})
	if err != nil {
		if writeManagedBySync(w, err) {
			return
		}
		switch {
		case errors.Is(err, policy.ErrUnknownLinkedControl):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, policy.ErrTitleRequired),
			errors.Is(err, policy.ErrBodyRequired),
			errors.Is(err, policy.ErrOwnerRoleRequired),
			errors.Is(err, policy.ErrApproverRoleRequired),
			errors.Is(err, policy.ErrCreatedByRequired):
			httpresp.WriteError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, policy.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
		case errors.Is(err, policy.ErrWrongState):
			httpresp.WriteError(w, http.StatusConflict, "only a draft policy can be edited; create a new version of a published policy")
		default:
			httperr.WriteInternal(w, r, "update policy draft", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(updated)})
}

// setControlsReq is the PATCH /v1/policies/{id}/controls body: the whole
// link set, replaced.
type setControlsReq struct {
	LinkedControlIDs []string `json:"linked_control_ids"`
}

// SetControls handles PATCH /v1/policies/{id}/controls (#2852). It
// replaces a published synced policy's control links in place: the page
// carries the text, version and review date, and the links are kept in
// security-atlas. It is the one in-tool change a synced policy accepts.
// Any other policy answers 409 and changes its links in a draft or a new
// version. The role is the draft-edit one (`write` on `policies`). A
// change is audit-logged with the links before and after; the same set
// again writes nothing.
func (h *Handler) SetControls(w http.ResponseWriter, r *http.Request) {
	ctx, cred, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	// Defense in depth: OPA admits only admin and grc_engineer here (#2664).
	if !authz.IsTenantApprover(cred) {
		httpresp.WriteError(w, http.StatusForbidden, "admin or grc_engineer role required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var req setControlsReq
	if !decodePolicyBody(w, r, &req) {
		return
	}
	if req.LinkedControlIDs == nil {
		httpresp.WriteError(w, http.StatusBadRequest, "linked_control_ids is required ([] removes every link)")
		return
	}
	linkedIDs, err := parseUUIDs(req.LinkedControlIDs)
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "linked_control_ids contains invalid UUID: "+err.Error())
		return
	}
	updated, err := h.store.SetSyncedLinks(ctx, id, linkedIDs, actorOf(cred))
	if err != nil {
		switch {
		case errors.Is(err, policy.ErrNotFound):
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
		case errors.Is(err, policy.ErrNotSyncedPolicy):
			httpresp.WriteError(w, http.StatusConflict, err.Error())
		case errors.Is(err, policy.ErrUnknownLinkedControl):
			httpresp.WriteError(w, http.StatusUnprocessableEntity, err.Error())
		default:
			httperr.WriteInternal(w, r, "set policy controls", err)
		}
		return
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"policy": wireFromPolicy(updated)})
}

// PDF handles GET /v1/policies/{id}/pdf (AC-5). Returns
// application/pdf. The render path is real (not a stub); the integration
// test asserts the leading `%PDF-` magic bytes.
func (h *Handler) PDF(w http.ResponseWriter, r *http.Request) {
	ctx, _, ok := h.tenantCredContext(r)
	if !ok {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	p, err := h.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, policy.ErrNotFound) {
			httpresp.WriteError(w, http.StatusNotFound, "policy not found")
			return
		}
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "get policy", err)
		return
	}
	doc := policypdf.Doc{
		Title:        p.Title,
		Version:      p.Version,
		OwnerRole:    p.OwnerRole,
		ApproverRole: p.ApproverRole,
		Status:       p.Status,
		BodyMd:       p.BodyMd,
	}
	if p.EffectiveDate != nil {
		doc.EffectiveDate = p.EffectiveDate.Format("2006-01-02")
	}
	// No deadline here: policypdf.Render applies the shared limiter's
	// (ATLAS_PDF_RENDER_TIMEOUT), and a shorter one would cap it.
	pdfBytes, err := h.renderPDF(pdfrender.WithExport(r.Context(), "policy", r.URL.Path), doc)
	if err != nil {
		writePDFRenderErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="policy-%s.pdf"`, p.ID.String()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdfBytes)
}

// ----- helpers -----

// writePDFRenderErr answers a failed policy PDF render. A deployment with no
// chrome installed gets 409 feature_not_enabled: retrying cannot install
// chrome, so it is a refusal about the deployment, not a server failure
// (#2786). A render deadline or a full render queue clears on its own, so
// each is a 503 with Retry-After. Anything else is a 500.
func writePDFRenderErr(w http.ResponseWriter, r *http.Request, err error) {
	var msg, reason string
	switch {
	case errors.Is(err, policypdf.ErrChromeUnavailable):
		logPDFDegradation(r, "chrome_absent")
		httpresp.WriteFeatureNotEnabled(w, "PDF export is not enabled on this deployment: chrome is not installed")
		return
	case errors.Is(err, pdfrender.ErrRenderDeadline):
		msg, reason = "PDF rendering unavailable: render deadline exceeded, retry shortly", "render_deadline_exceeded"
	case errors.Is(err, pdfrender.ErrQueueSaturated):
		msg, reason = "PDF rendering busy: too many concurrent renders, retry shortly", "render_queue_saturated"
	default:
		if httperr.ClientGone(w, r, err) {
			return
		}
		httperr.WriteInternal(w, r, "render pdf", err)
		return
	}
	logPDFDegradation(r, reason)
	w.Header().Set("Retry-After", strconv.Itoa(pdfrender.RetryAfterSeconds))
	httpresp.WriteError(w, http.StatusServiceUnavailable, msg)
}

// logPDFDegradation emits the same WARN as the other PDF exports, so the
// degradation modes are searchable in logs.
func logPDFDegradation(r *http.Request, reason string) {
	slog.WarnContext(r.Context(), "pdf render degraded",
		"artifact", "policy",
		"reason", reason,
		"path", r.URL.Path,
	)
}

// managedBySyncMsg answers an in-tool edit of a synced policy (#2852),
// naming the system it is synced from (#2837). Its page is the
// authority, so the edit is made there.
func managedBySyncMsg(source string) string {
	if source == "" {
		source = policy.SyncSourceConfluence
	}
	return "managed in " + source + ": this policy is synced from its source page; edit it there"
}

// writeManagedBySync answers 409 when err is policy.ErrManagedBySync and
// reports whether it did.
func writeManagedBySync(w http.ResponseWriter, err error) bool {
	source, ok := policy.SyncSourceOf(err)
	if !ok {
		return false
	}
	httpresp.WriteError(w, http.StatusConflict, managedBySyncMsg(source))
	return true
}

func (h *Handler) writeCreateErr(w http.ResponseWriter, r *http.Request, err error) {
	if writeManagedBySync(w, err) {
		return
	}
	switch {
	case errors.Is(err, policy.ErrTitleRequired),
		errors.Is(err, policy.ErrVersionRequired),
		errors.Is(err, policy.ErrBodyRequired),
		errors.Is(err, policy.ErrOwnerRoleRequired),
		errors.Is(err, policy.ErrApproverRoleRequired),
		errors.Is(err, policy.ErrCreatedByRequired),
		errors.Is(err, policy.ErrPredecessorNotFound),
		errors.Is(err, policy.ErrInvalidSourceAttribution):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, policy.ErrUnknownLinkedControl):
		httpresp.WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, policy.ErrPredecessorNotPublished),
		errors.Is(err, policy.ErrPredecessorTaken):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	default:
		httperr.WriteInternal(w, r, "create policy", err)
	}
}

// maxPolicyBodyBytes caps a policy create or draft-edit request body
// (#2446). body_md is the bulk of it; 1 MiB is far above any real policy
// document and keeps one request from holding unbounded memory.
const maxPolicyBodyBytes = 1 << 20

// decodePolicyBody decodes a create or draft-edit request into dst under
// maxPolicyBodyBytes. It writes 413 for an oversized body and 400 for any
// other decode failure, and reports whether the caller should continue.
func decodePolicyBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxPolicyBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpresp.WriteError(w, http.StatusRequestEntityTooLarge, "request body exceeds 1 MiB")
			return false
		}
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// actorOf names the person behind a credential: the bare users(id) uuid,
// whether the caller is a JWT ("user:<uuid>") or a key bound to the user
// ("<uuid>"), else the credential's principal (credstore.PrincipalOf). A
// JWT credential's id is per token ("jwt:"+jti), and the two UserID shapes
// differ, so comparing either raw would let one person submit through one
// and approve through another (#1807). A machine JWT is recorded by its
// principal, not its token id, which approval would read as a pre-#1807
// session submitter (#2101).
func actorOf(cred credstore.Credential) string {
	return credstore.PrincipalOf(cred)
}

func (h *Handler) writeTransitionErr(w http.ResponseWriter, r *http.Request, err error) {
	if writeManagedBySync(w, err) {
		return
	}
	switch {
	case errors.Is(err, policy.ErrNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "policy not found")
	case errors.Is(err, policy.ErrSelfApproval),
		errors.Is(err, policy.ErrEditorApproval):
		httpresp.WriteSelfApproval(w, err.Error())
	case errors.Is(err, policy.ErrEditorNotPerson),
		errors.Is(err, policy.ErrApproverNotPerson):
		httpresp.WriteError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, policy.ErrSubmitterUnknown):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, policy.ErrUnknownLinkedControl):
		httpresp.WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, policy.ErrWrongState):
		httpresp.WriteError(w, http.StatusConflict, "policy not in expected state for this transition")
	default:
		httperr.WriteInternal(w, r, "transition", err)
	}
}

func (h *Handler) writePublishErr(w http.ResponseWriter, r *http.Request, err error) {
	if writeManagedBySync(w, err) {
		return
	}
	switch {
	case errors.Is(err, policy.ErrOrphanPublish):
		httpresp.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, policy.ErrNoLiveLinkedControl):
		httpresp.WriteError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, policy.ErrNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "policy not found")
	case errors.Is(err, policy.ErrWrongState):
		httpresp.WriteError(w, http.StatusConflict, "policy not in expected state for publish")
	case errors.Is(err, policy.ErrInvalidVersion):
		httpresp.WriteError(w, http.StatusBadRequest, err.Error())
	default:
		httperr.WriteInternal(w, r, "publish policy", err)
	}
}

func (h *Handler) tenantCredContext(r *http.Request) (context.Context, credstore.Credential, bool) {
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok || cred.TenantID == "" {
		return nil, credstore.Credential{}, false
	}
	if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
		return nil, credstore.Credential{}, false
	}
	return r.Context(), cred, true
}

func wireFromPolicy(p policy.Policy) policyWire {
	out := policyWire{
		ID:                          p.ID.String(),
		Title:                       p.Title,
		Version:                     p.Version,
		BodyMd:                      p.BodyMd,
		OwnerRole:                   p.OwnerRole,
		ApproverRole:                p.ApproverRole,
		LinkedControlIDs:            uuidsToStrings(p.LinkedControlIDs),
		AcknowledgmentRequiredRoles: append([]string{}, p.AcknowledgmentRequiredRoles...),
		Status:                      p.Status,
		SourceAttribution:           p.SourceAttribution,
		CreatedBy:                   p.CreatedBy,
		SubmittedAt:                 p.SubmittedAt,
		SubmittedBy:                 p.SubmittedBy,
		ApprovedAt:                  p.ApprovedAt,
		ApprovedBy:                  p.ApprovedBy,
		SelfApproved:                p.SelfApproved,
		PublishedAt:                 p.PublishedAt,
		PublishedBy:                 p.PublishedBy,
		SupersededAt:                p.SupersededAt,
		NextReviewAt:                p.NextReviewAt,
		ReviewStatus:                p.ReviewStatus(time.Now()),
		Imported:                    p.IsImported(),
		HistoricalApproverName:      p.HistoricalApproverName,
		SourceURL:                   p.SourceURL,
		ImportedBy:                  p.ImportedBy,
		ImportedAt:                  p.ImportedAt,
		SyncDrift:                   syncDriftWire(p.SyncDriftDetectedAt, p.SyncDriftBodySHA256),
		SyncPropertyDrift:           syncPropertyDriftWire(p.SyncPropertyDriftDetectedAt, p.SyncPropertyDriftKeys),
		SyncMissingSince:            p.SyncMissingSince,
		SyncUnreadable:              syncUnreadableWire(p.SyncUnreadableSince, p.SyncUnreadableReason),
		SyncSource:                  p.SyncSource,
		CreatedAt:                   p.CreatedAt,
		UpdatedAt:                   p.UpdatedAt,
	}
	if p.HistoricalApprovedAt != nil {
		s := p.HistoricalApprovedAt.Format("2006-01-02")
		out.HistoricalApprovedAt = &s
	}
	if p.PredecessorID != nil {
		s := p.PredecessorID.String()
		out.PredecessorID = &s
	}
	if p.EffectiveDate != nil {
		s := p.EffectiveDate.Format("2006-01-02")
		out.EffectiveDate = &s
	}
	// AC-7: surface the orphan_policy warning on every read response when
	// the row has zero linked controls.
	if p.IsOrphan() {
		out.Warnings = append(out.Warnings, policy.WarningOrphanPolicy)
	}
	return out
}

func parseUUIDs(strs []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(strs))
	for _, s := range strs {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

func uuidsToStrings(us []uuid.UUID) []string {
	out := make([]string, len(us))
	for i, u := range us {
		out[i] = u.String()
	}
	return out
}
