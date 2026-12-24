// Package tenants serves the slice-144 HTTP API for the tenants
// primitive. v1 ships exactly one mutator:
//
//	GET   /v1/tenants/{id}   read the caller's own tenant (#3210)
//	PATCH /v1/tenants/{id}   rename a tenant
//
// The endpoint is gated on authz.IsTenantAdmin: the caller's live
// tenant admin role, or an admin credential (super_admin, or an
// admin-flagged key). That includes allow_self_approval: an
// organisation admin manages their own organisation's settings
// (#2443, following #2503). Changing allow_self_approval, setting
// bundle_gate_mode to advisory or moving it off mandatory_tests also takes
// a web sign-in. It applies to the caller's CURRENT tenant only; cross-tenant patching is refused by the id check and
// by RLS even if the role gate were bypassed.
//
// What this slice does NOT ship (per the slice 144 spec):
//
//   - Slug rename — out of scope (affects URLs).
//   - Tenant logo / branding / metadata — out of scope.
//   - Tenant rename history rendering — audit-log captures the
//     trail; no dedicated UI to view rename history at v1.
//   - Per-tenant URL routing changes — out of scope.
package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/controls"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Handler bundles the slice-144 routes. The store is a *pgxpool.Pool
// because every write opens its own transaction (UPDATE + audit-log
// row are atomic via tenancy.ApplyTenant).
type Handler struct {
	pool *pgxpool.Pool
}

// New constructs a tenants Handler over a *pgxpool.Pool.
func New(pool *pgxpool.Pool) *Handler {
	return &Handler{pool: pool}
}

// Wire types ---------------------------------------------------------

// patchTenantRequest is the request body for PATCH /v1/tenants/{id}.
//
// Each field is a pointer so the absence of the field can be distinguished
// from an explicit value. A PATCH may carry any subset of the fields; a PATCH
// that carries none is a 400 (nothing to change).
//
//   - Name (slice 144): rename the tenant.
//   - BundleGateMode (slice 608): set the control-bundle upload gate policy
//     (strict | advisory | mandatory_tests). Setting it to advisory takes
//     a web sign-in.
//   - RiskReviewCadenceDays (#2059): days from a risk's creation to its
//     default review date (1..3650). Affects new risks only.
//   - AllowSelfApproval (#2101): whether the requester of a policy,
//     framework-scope or exception approval may approve it themselves.
//     Such approvals are flagged self-approved. Admin-only, like every
//     field here; each change is written to me_audit_log. Changing it
//     also takes a web sign-in; sending the stored value is no change.
//   - VendorInitialReviewDays (#2201): days after a vendor's creation that
//     its first review is due (1..365). Moves the first review date of every
//     vendor not yet reviewed.
type patchTenantRequest struct {
	Name                    *string `json:"name"`
	BundleGateMode          *string `json:"bundle_gate_mode"`
	RiskReviewCadenceDays   *int    `json:"risk_review_cadence_days"`
	AllowSelfApproval       *bool   `json:"allow_self_approval"`
	VendorInitialReviewDays *int    `json:"vendor_initial_review_days"`
}

// TenantResponse is the 200 body of GET and PATCH /v1/tenants/{id}.
type TenantResponse struct {
	Tenant TenantSettings `json:"tenant"`
}

// TenantSettings is the JSON shape of a tenant row on the wire.
type TenantSettings struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	IsBootstrapTenant bool   `json:"is_bootstrap_tenant"`
	// BundleGateMode is the slice-608 per-tenant control-bundle upload gate
	// policy: strict (default) | advisory | mandatory_tests. Settable via the
	// PATCH body alongside (or instead of) name.
	BundleGateMode string `json:"bundle_gate_mode"`
	// RiskReviewCadenceDays is the #2059 organisation risk review cadence: a
	// risk created without a review date is due this many days after it was
	// created. Default 365.
	RiskReviewCadenceDays int `json:"risk_review_cadence_days"`
	// AllowSelfApproval is the #2101 organisation setting: when true, the
	// requester of an approval may approve it, and the record is flagged
	// self-approved. Default false.
	AllowSelfApproval bool `json:"allow_self_approval"`
	// VendorInitialReviewDays is the #2061 vendor initial-review window: a
	// vendor that has never been reviewed is due for its first review this
	// many days after it was created. Default 30.
	VendorInitialReviewDays int       `json:"vendor_initial_review_days"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}

// Validation constants -----------------------------------------------

const (
	// maxNameLenBytes caps the rename input. 64 UTF-8 bytes mirrors
	// the slice-024 vendor.name + slice-022 policies.name caps; the
	// slice-192 tenant-switcher dropdown is laid out for ~32 visible
	// characters and 64 bytes accommodates emoji / non-Latin scripts
	// without truncation surprises.
	maxNameLenBytes = 64

	// auditActionTenantRename is the me_audit_log.action value
	// written on a successful rename. CHECK constraint extended in
	// migration 20260521010000_tenants_rename.sql.
	auditActionTenantRename = "tenant_rename"

	// auditActionTenantGatePolicy is the me_audit_log.action value written on
	// a successful control-bundle gate-policy change (slice 608). CHECK
	// constraint extended in migration 20260608030000_tenant_bundle_gate_mode.sql.
	auditActionTenantGatePolicy = "tenant_gate_policy_update"

	// auditActionTenantRiskReviewCadence is the me_audit_log.action value
	// written on a successful risk review cadence change (#2059). CHECK
	// constraint extended in migration 20261015000000_risk_review_cadence.sql.
	auditActionTenantRiskReviewCadence = "tenant_risk_review_cadence_update"

	// auditActionTenantSelfApproval is the me_audit_log.action value written
	// on a change to Allow self-approval (#2101). CHECK constraint extended
	// in migration 20261031000000_self_approval.sql.
	auditActionTenantSelfApproval = "tenant_self_approval_update"

	// minRiskReviewCadenceDays / maxRiskReviewCadenceDays bound the cadence,
	// mirroring tenants_risk_review_cadence_days_chk.
	minRiskReviewCadenceDays = 1
	maxRiskReviewCadenceDays = 3650

	// auditActionTenantVendorInitialReview is the me_audit_log.action value
	// written on a change to the vendor initial-review window (#2201). CHECK
	// constraint extended in migration
	// 20261116000000_vendor_initial_review_audit.sql.
	auditActionTenantVendorInitialReview = "tenant_vendor_initial_review_update"

	// minVendorInitialReviewDays / maxVendorInitialReviewDays bound the
	// window, mirroring tenants_vendor_initial_review_days_chk.
	minVendorInitialReviewDays = 1
	maxVendorInitialReviewDays = 365
)

// GetTenant handles GET /v1/tenants/{id} (#3210): the caller's own tenant
// row, behind the same gates as PatchTenant, so whoever may change a setting
// can read its stored value.
func (h *Handler) GetTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := h.authorizeTenant(w, r)
	if !ok {
		return
	}
	var out TenantSettings
	err := h.inTx(ctx, func(ctx context.Context, q *dbx.Queries) error {
		row, gerr := q.GetTenantByID(ctx, pgtypeUUID(id))
		if gerr != nil {
			if errors.Is(gerr, pgx.ErrNoRows) {
				return errTenantNotFound
			}
			return fmt.Errorf("read tenant: %w", gerr)
		}
		out = tenantFromGetRow(row)
		return nil
	})
	switch {
	case errors.Is(err, errTenantNotFound):
		httpresp.WriteError(w, http.StatusNotFound, "tenant not found")
	case err != nil:
		httperr.WriteInternal(w, r, "read tenant", err)
	default:
		httpresp.WriteJSON(w, http.StatusOK, TenantResponse{Tenant: out})
	}
}

// authorizeTenant resolves the {id} path tenant and admits only an admin of
// it. On refusal it has written the response and returns false.
func (h *Handler) authorizeTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	ctx := r.Context()

	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "id must be a UUID")
		return uuid.Nil, false
	}

	// Caller's tenant scope. The slice-033 tenancymw lifts the
	// credential's TenantID onto the request context; we resolve
	// here and require an exact match with the URL id. This is
	// the "no cross-tenant rename" leg (P0 anti-criterion); RLS
	// is the load-bearing second leg.
	callerTenantStr, terr := tenancy.TenantFromContext(ctx)
	if terr != nil {
		httpresp.WriteError(w, http.StatusUnauthorized, "tenant context missing")
		return uuid.Nil, false
	}
	callerTenantID, perr := uuid.Parse(callerTenantStr)
	if perr != nil {
		httpresp.WriteError(w, http.StatusInternalServerError, "invalid tenant in context")
		return uuid.Nil, false
	}
	if callerTenantID != id {
		// Same 403 body shape for "doesn't exist" and "no access"
		// to avoid the membership-enumeration timing leak.
		httpresp.WriteError(w, http.StatusForbidden, "tenant not accessible")
		return uuid.Nil, false
	}

	// Authority gate. Per-tenant admin (cred.IsAdmin on the slice-034
	// path) OR super_admin (claims.SuperAdmin on the slice-190 JWT
	// path). Either grants rename authority on the caller's CURRENT
	// tenant.
	if !h.callerCanRename(ctx) {
		httpresp.WriteError(w, http.StatusForbidden, "admin or super_admin required")
		return uuid.Nil, false
	}
	return id, true
}

// PatchTenant handles PATCH /v1/tenants/{id}.
//
//  1. Parse + validate the URL id.
//  2. Resolve caller's tenant context and authority. The caller's
//     tenant_id MUST equal the URL id (RLS enforces; this is a
//     second leg for clearer 4xx vs 5xx discrimination).
//  3. Decode body; normalize + validate name.
//  4. Open a transaction under the caller's tenant GUC; UPDATE
//     tenants; INSERT me_audit_log with action='tenant_rename';
//     commit.
//  5. Emit to the external audit sink (slice 126).
//  6. Return the post-update wire shape.
func (h *Handler) PatchTenant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, ok := h.authorizeTenant(w, r)
	if !ok {
		return
	}

	var req patchTenantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// A PATCH must carry at least one mutator. Each field is independently
	// optional; none present is a 400 (nothing to change).
	if req.Name == nil && req.BundleGateMode == nil && req.RiskReviewCadenceDays == nil && req.AllowSelfApproval == nil && req.VendorInitialReviewDays == nil {
		httpresp.WriteError(w, http.StatusBadRequest, "name, bundle_gate_mode, risk_review_cadence_days, allow_self_approval or vendor_initial_review_days is required")
		return
	}
	if !validRiskReviewCadence(req.RiskReviewCadenceDays) {
		httpresp.WriteError(w, http.StatusBadRequest, "risk_review_cadence_days must be between 1 and 3650")
		return
	}
	if !validVendorInitialReviewDays(req.VendorInitialReviewDays) {
		httpresp.WriteError(w, http.StatusBadRequest, "vendor_initial_review_days must be between 1 and 365")
		return
	}

	var normalizedName string
	if req.Name != nil {
		n, verr := normalizeName(*req.Name)
		if verr != nil {
			httpresp.WriteError(w, http.StatusBadRequest, verr.Error())
			return
		}
		normalizedName = n
	}

	var gateMode string
	if req.BundleGateMode != nil {
		m, ok := controls.ParseGateMode(*req.BundleGateMode)
		if !ok || *req.BundleGateMode == "" {
			// Empty string is not a valid explicit value (ParseGateMode maps ""
			// to the default for READ paths, but a PATCH must name a concrete
			// mode). Reject both the empty and the unknown case.
			httpresp.WriteError(w, http.StatusBadRequest, "bundle_gate_mode must be one of: strict, advisory, mandatory_tests")
			return
		}
		gateMode = string(m)
	}

	// Resolve the actor id for the audit row. Prefer the JWT
	// subject (sub claim) when present; fall back to the slice-034
	// credential's UserID.
	actorUserID := actorFromContext(ctx)
	// The acting credential, recorded on every audit row even when the
	// caller is not a user and actorUserID is uuid.Nil (#2329).
	actorPrincipal := principalFromContext(ctx)

	// Single transaction: read current row (for audit before/after); UPDATE
	// the requested field(s); INSERT one me_audit_log row per mutator. All run
	// under the caller's tenant GUC.
	var (
		before              TenantSettings
		after               TenantSettings
		selfApprovalChanged bool
	)
	err := h.inTx(ctx, func(ctx context.Context, q *dbx.Queries) error {
		if _, lerr := q.LockTenant(ctx, pgtypeUUID(id)); lerr != nil {
			if errors.Is(lerr, pgx.ErrNoRows) {
				return errTenantNotFound
			}
			return fmt.Errorf("lock tenant: %w", lerr)
		}
		current, gerr := q.GetTenantByID(ctx, pgtypeUUID(id))
		if gerr != nil {
			return fmt.Errorf("read tenant: %w", gerr)
		}
		before = tenantFromGetRow(current)
		after = before

		// Changing Allow self-approval switches the second-person rule, so it
		// takes a web sign-in (ADR 0030 section 9). For both checks, sending
		// the stored value is no change. Checked before any write.
		selfApprovalChanged = req.AllowSelfApproval != nil && *req.AllowSelfApproval != before.AllowSelfApproval
		// Setting the bundle gate to advisory accepts controls whose tests
		// fail, and leaving mandatory_tests accepts controls with no tests,
		// so both take one too.
		gateNeedsWeb := req.BundleGateMode != nil && before.BundleGateMode != gateMode &&
			(gateMode == string(controls.GateModeAdvisory) ||
				before.BundleGateMode == string(controls.GateModeMandatoryTests))
		if (selfApprovalChanged || gateNeedsWeb) && !jwtmw.IsWebSignIn(ctx) {
			return errWebSignInRequired
		}

		if req.Name != nil {
			updated, uerr := q.UpdateTenantName(ctx, dbx.UpdateTenantNameParams{
				ID:   pgtypeUUID(id),
				Name: normalizedName,
			})
			if uerr != nil {
				// Duplicate name → 409. The expression UNIQUE index
				// `idx_tenants_lower_name` raises sqlstate 23505.
				var pgErr *pgconn.PgError
				if errors.As(uerr, &pgErr) && pgErr.Code == "23505" {
					return errDuplicateName
				}
				return fmt.Errorf("update tenant name: %w", uerr)
			}
			after = tenantFromUpdateNameRow(updated)

			beforeBlob, _ := json.Marshal(map[string]any{"name": before.Name})
			afterBlob, _ := json.Marshal(map[string]any{"name": after.Name})
			if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
				TenantID:       pgtypeUUID(id),
				UserID:         pgtypeUUID(actorUserID),
				ActorPrincipal: actorPrincipal,
				Action:         auditActionTenantRename,
				Before:         beforeBlob,
				After:          afterBlob,
			}); err != nil {
				return fmt.Errorf("audit insert (rename): %w", err)
			}
		}

		if req.BundleGateMode != nil {
			updated, uerr := q.UpdateTenantBundleGateMode(ctx, dbx.UpdateTenantBundleGateModeParams{
				ID:             pgtypeUUID(id),
				BundleGateMode: gateMode,
			})
			if uerr != nil {
				return fmt.Errorf("update tenant gate mode: %w", uerr)
			}
			beforeMode := after.BundleGateMode // post-rename baseline if both changed
			after = tenantFromUpdateGateModeRow(updated)

			beforeBlob, _ := json.Marshal(map[string]any{"bundle_gate_mode": beforeMode})
			afterBlob, _ := json.Marshal(map[string]any{"bundle_gate_mode": after.BundleGateMode})
			if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
				TenantID:       pgtypeUUID(id),
				UserID:         pgtypeUUID(actorUserID),
				ActorPrincipal: actorPrincipal,
				Action:         auditActionTenantGatePolicy,
				Before:         beforeBlob,
				After:          afterBlob,
			}); err != nil {
				return fmt.Errorf("audit insert (gate policy): %w", err)
			}
		}

		if req.RiskReviewCadenceDays != nil {
			updated, uerr := q.UpdateTenantRiskReviewCadence(ctx, dbx.UpdateTenantRiskReviewCadenceParams{
				ID:                    pgtypeUUID(id),
				RiskReviewCadenceDays: int32(*req.RiskReviewCadenceDays), //nolint:gosec // bounded to 1..3650 by validRiskReviewCadence
			})
			if uerr != nil {
				return fmt.Errorf("update tenant risk review cadence: %w", uerr)
			}
			beforeDays := after.RiskReviewCadenceDays
			after = tenantFromUpdateRiskReviewCadenceRow(updated)

			beforeBlob, _ := json.Marshal(map[string]any{"risk_review_cadence_days": beforeDays})
			afterBlob, _ := json.Marshal(map[string]any{"risk_review_cadence_days": after.RiskReviewCadenceDays})
			if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
				TenantID:       pgtypeUUID(id),
				UserID:         pgtypeUUID(actorUserID),
				ActorPrincipal: actorPrincipal,
				Action:         auditActionTenantRiskReviewCadence,
				Before:         beforeBlob,
				After:          afterBlob,
			}); err != nil {
				return fmt.Errorf("audit insert (risk review cadence): %w", err)
			}
		}

		if selfApprovalChanged {
			updated, uerr := q.UpdateTenantAllowSelfApproval(ctx, dbx.UpdateTenantAllowSelfApprovalParams{
				ID:                pgtypeUUID(id),
				AllowSelfApproval: *req.AllowSelfApproval,
			})
			if uerr != nil {
				return fmt.Errorf("update tenant allow self-approval: %w", uerr)
			}
			beforeAllow := after.AllowSelfApproval
			after = tenantFromUpdateAllowSelfApprovalRow(updated)

			beforeBlob, _ := json.Marshal(map[string]any{"allow_self_approval": beforeAllow})
			afterBlob, _ := json.Marshal(map[string]any{"allow_self_approval": after.AllowSelfApproval})
			if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
				TenantID:       pgtypeUUID(id),
				UserID:         pgtypeUUID(actorUserID),
				ActorPrincipal: actorPrincipal,
				Action:         auditActionTenantSelfApproval,
				Before:         beforeBlob,
				After:          afterBlob,
			}); err != nil {
				return fmt.Errorf("audit insert (allow self-approval): %w", err)
			}
		}

		if req.VendorInitialReviewDays != nil {
			updated, uerr := q.UpdateTenantVendorInitialReviewDays(ctx, dbx.UpdateTenantVendorInitialReviewDaysParams{
				ID:                      pgtypeUUID(id),
				VendorInitialReviewDays: int32(*req.VendorInitialReviewDays), //nolint:gosec // bounded to 1..365 by validVendorInitialReviewDays
			})
			if uerr != nil {
				return fmt.Errorf("update tenant vendor initial review window: %w", uerr)
			}
			beforeDays := after.VendorInitialReviewDays
			after = tenantFromUpdateVendorInitialReviewRow(updated)

			beforeBlob, _ := json.Marshal(map[string]any{"vendor_initial_review_days": beforeDays})
			afterBlob, _ := json.Marshal(map[string]any{"vendor_initial_review_days": after.VendorInitialReviewDays})
			if err := q.InsertMeAuditLog(ctx, dbx.InsertMeAuditLogParams{
				TenantID:       pgtypeUUID(id),
				UserID:         pgtypeUUID(actorUserID),
				ActorPrincipal: actorPrincipal,
				Action:         auditActionTenantVendorInitialReview,
				Before:         beforeBlob,
				After:          afterBlob,
			}); err != nil {
				return fmt.Errorf("audit insert (vendor initial review window): %w", err)
			}
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, errWebSignInRequired):
			httpresp.WriteJSON(w, http.StatusForbidden, map[string]string{
				"error":   webSignInMessage,
				"code":    "web_sign_in_required",
				"message": webSignInMessage,
			})
		case errors.Is(err, errDuplicateName):
			httpresp.WriteError(w, http.StatusConflict, "another tenant already uses this name")
		case errors.Is(err, errTenantNotFound):
			// Same 404-shaped body — RLS would also have swallowed
			// the row; the explicit check is for clarity.
			httpresp.WriteError(w, http.StatusNotFound, "tenant not found")
		default:
			httperr.WriteInternal(w, r, "update tenant", err)
		}
		return
	}

	// Slice 126: fan out the meta-audit row(s) to the external sink.
	if req.Name != nil {
		sinkPayload, _ := json.Marshal(map[string]any{
			"before": map[string]any{"name": before.Name},
			"after":  map[string]any{"name": after.Name},
		})
		sink.EmitDefault(ctx, unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorUserID.String(),
			TenantID:      id,
			Kind:          unifiedlog.KindMe,
			TargetType:    "tenant",
			TargetID:      id.String(),
			Action:        auditActionTenantRename,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}
	if req.BundleGateMode != nil {
		sinkPayload, _ := json.Marshal(map[string]any{
			"before": map[string]any{"bundle_gate_mode": before.BundleGateMode},
			"after":  map[string]any{"bundle_gate_mode": after.BundleGateMode},
		})
		sink.EmitDefault(ctx, unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorUserID.String(),
			TenantID:      id,
			Kind:          unifiedlog.KindMe,
			TargetType:    "tenant",
			TargetID:      id.String(),
			Action:        auditActionTenantGatePolicy,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}
	if req.RiskReviewCadenceDays != nil {
		sinkPayload, _ := json.Marshal(map[string]any{
			"before": map[string]any{"risk_review_cadence_days": before.RiskReviewCadenceDays},
			"after":  map[string]any{"risk_review_cadence_days": after.RiskReviewCadenceDays},
		})
		sink.EmitDefault(ctx, unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorUserID.String(),
			TenantID:      id,
			Kind:          unifiedlog.KindMe,
			TargetType:    "tenant",
			TargetID:      id.String(),
			Action:        auditActionTenantRiskReviewCadence,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}
	if selfApprovalChanged {
		sinkPayload, _ := json.Marshal(map[string]any{
			"before": map[string]any{"allow_self_approval": before.AllowSelfApproval},
			"after":  map[string]any{"allow_self_approval": after.AllowSelfApproval},
		})
		sink.EmitDefault(ctx, unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorUserID.String(),
			TenantID:      id,
			Kind:          unifiedlog.KindMe,
			TargetType:    "tenant",
			TargetID:      id.String(),
			Action:        auditActionTenantSelfApproval,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}
	if req.VendorInitialReviewDays != nil {
		sinkPayload, _ := json.Marshal(map[string]any{
			"before": map[string]any{"vendor_initial_review_days": before.VendorInitialReviewDays},
			"after":  map[string]any{"vendor_initial_review_days": after.VendorInitialReviewDays},
		})
		sink.EmitDefault(ctx, unifiedlog.Entry{
			OccurredAt:    time.Now().UTC(),
			ActorID:       actorUserID.String(),
			TenantID:      id,
			Kind:          unifiedlog.KindMe,
			TargetType:    "tenant",
			TargetID:      id.String(),
			Action:        auditActionTenantVendorInitialReview,
			RowID:         uuid.New(),
			SubjectModule: unifiedlog.SubjectModuleCore,
			PayloadJSON:   sinkPayload,
		})
	}

	httpresp.WriteJSON(w, http.StatusOK, TenantResponse{Tenant: after})
}

// callerCanRename returns true when the caller is an admin of its
// current tenant: authz.IsTenantAdmin, the same gate #2503 put on the
// tenant-scoped /v1/admin routes. It reads the live user_roles that
// authzmw resolved for this request, not the JWT role claim, which
// outlives a role revoke (#2381). A super_admin JWT and an
// admin-flagged key carry cred.IsAdmin and pass.
func (h *Handler) callerCanRename(ctx context.Context) bool {
	if claims := jwtmw.FromContext(ctx); claims != nil && claims.SuperAdmin {
		return true
	}
	cred, ok := authctx.CredentialFromContext(ctx)
	return ok && authz.IsTenantAdmin(cred)
}

// inTx opens a transaction under the caller's tenant GUC and invokes
// fn. ApplyTenant reads tenant id from ctx (slice-033 tenancymw) and
// runs `SELECT set_config('app.current_tenant', ...)`; every
// downstream query inherits the RLS scope.
func (h *Handler) inTx(ctx context.Context, fn func(context.Context, *dbx.Queries) error) error {
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return fmt.Errorf("apply tenant: %w", err)
	}
	if err := fn(ctx, dbx.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ----- helpers -----

var (
	errDuplicateName  = errors.New("tenants: duplicate name")
	errTenantNotFound = errors.New("tenants: not found")

	errWebSignInRequired = errors.New("tenants: web sign-in required")
)

// webSignInMessage is what a caller without a web sign-in is told.
const webSignInMessage = "Do this in the web app, in Settings. " +
	"A token from an API key, a machine client or a command-line login cannot change " +
	"Allow self-approval, set the bundle gate to advisory or move it off mandatory_tests. " +
	"If you are already in the web app, sign out and sign in again."

// normalizeName trims whitespace, NFC-normalizes, enforces the byte
// cap, and rejects control characters / null bytes. Returns the
// canonical string the DB stores.
func normalizeName(in string) (string, error) {
	trimmed := strings.TrimSpace(in)
	if trimmed == "" {
		return "", errors.New("name must not be empty")
	}
	// NFC normalization — Cyrillic А and Latin A still differ post-NFC
	// (the confusables question is recorded as accepted-risk per the
	// migration header D5), but visually-equivalent decomposed forms
	// collapse here.
	nfc := norm.NFC.String(trimmed)
	if !utf8.ValidString(nfc) {
		return "", errors.New("name must be valid UTF-8")
	}
	if len(nfc) > maxNameLenBytes {
		return "", fmt.Errorf("name exceeds %d UTF-8 bytes", maxNameLenBytes)
	}
	for _, r := range nfc {
		// Reject control chars (Cc) + null. Whitespace inside the
		// string is fine; trim above removed leading/trailing.
		if r == 0 {
			return "", errors.New("name must not contain null bytes")
		}
		if unicode.IsControl(r) {
			return "", errors.New("name must not contain control characters")
		}
	}
	return nfc, nil
}

// actorFromContext resolves the actor id for the audit row. JWT sub
// claim first; falls back to the slice-034 credential's UserID.
// Returns uuid.Nil for non-UUID actor ids (bootstrap-key callers
// etc.) — the audit row still writes with a zero-UUID and the
// payload preserves the actor's stable string via the sink fanout.
func actorFromContext(ctx context.Context) uuid.UUID {
	if claims := jwtmw.FromContext(ctx); claims != nil {
		if u, err := uuid.Parse(claims.Subject); err == nil {
			return u
		}
	}
	if cred, ok := authctx.CredentialFromContext(ctx); ok {
		if u, ok := credstore.CallerUserID(cred); ok {
			return u
		}
	}
	return uuid.Nil
}

// principalFromContext is the acting credential's principal for the audit
// row's actor_principal (#2329): credstore.PrincipalOf of the credential, else
// the JWT subject, else nil. An id, never a token.
func principalFromContext(ctx context.Context) *string {
	p := ""
	if cred, ok := authctx.CredentialFromContext(ctx); ok {
		p = credstore.PrincipalOf(cred)
	}
	if p == "" {
		if claims := jwtmw.FromContext(ctx); claims != nil {
			p = claims.Subject
		}
	}
	if p == "" {
		return nil
	}
	return &p
}

// tenantFromGetRow / tenantFromUpdateNameRow / tenantFromUpdateGateModeRow /
// tenantFromUpdateRiskReviewCadenceRow adapt the sqlc row shapes (identical
// fields, distinct generated types) to the wire shape. Slice 608 added
// bundle_gate_mode and #2059 risk_review_cadence_days to all of them.
func tenantFromGetRow(r dbx.GetTenantByIDRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

func tenantFromUpdateNameRow(r dbx.UpdateTenantNameRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

func tenantFromUpdateGateModeRow(r dbx.UpdateTenantBundleGateModeRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

func tenantFromUpdateRiskReviewCadenceRow(r dbx.UpdateTenantRiskReviewCadenceRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

func tenantFromUpdateAllowSelfApprovalRow(r dbx.UpdateTenantAllowSelfApprovalRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

func tenantFromUpdateVendorInitialReviewRow(r dbx.UpdateTenantVendorInitialReviewDaysRow) TenantSettings {
	return TenantSettings{
		ID:                      uuid.UUID(r.ID.Bytes).String(),
		Name:                    r.Name,
		IsBootstrapTenant:       r.IsBootstrapTenant,
		BundleGateMode:          r.BundleGateMode,
		RiskReviewCadenceDays:   int(r.RiskReviewCadenceDays),
		AllowSelfApproval:       r.AllowSelfApproval,
		VendorInitialReviewDays: int(r.VendorInitialReviewDays),
		CreatedAt:               r.CreatedAt.Time,
		UpdatedAt:               r.UpdatedAt.Time,
	}
}

// validRiskReviewCadence reports whether an optional cadence is absent or
// within minRiskReviewCadenceDays..maxRiskReviewCadenceDays.
func validRiskReviewCadence(days *int) bool {
	return days == nil || (*days >= minRiskReviewCadenceDays && *days <= maxRiskReviewCadenceDays)
}

func pgtypeUUID(u uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: u, Valid: true}
}

// validVendorInitialReviewDays reports whether an optional vendor
// initial-review window is absent or within
// minVendorInitialReviewDays..maxVendorInitialReviewDays.
func validVendorInitialReviewDays(days *int) bool {
	return days == nil || (*days >= minVendorInitialReviewDays && *days <= maxVendorInitialReviewDays)
}
