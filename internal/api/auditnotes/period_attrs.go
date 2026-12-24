package auditnotes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authzmw"
	"github.com/mgoodric/security-atlas/internal/audit/period"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// maxPeriodPeekBytes bounds how much of a POST /v1/audit-notes body the
// authz hydrator reads to find audit_period_id. A body longer than this is
// still served in full to the handler; the hydrator just finds no period in
// the prefix it read, and the write is denied for an auditor.
const maxPeriodPeekBytes = 1 << 20

// periodGetter is the one period.Store method the hydrator needs: a
// tenant-scoped lookup that returns period.ErrNotFound for an absent or
// cross-tenant id.
type periodGetter interface {
	Get(ctx context.Context, id uuid.UUID) (period.Period, error)
}

// PeriodResourceAttrs returns the authz resource-attrs hydrator for the
// audit-notes routes. It sets input.resource.attrs.audit_period_id from the
// POST /v1/audit-notes body (#2193) or the audit_period_id query parameter
// of GET /v1/audit-notes and /v1/audit-notes/thread, so the auditor.rego
// rules can compare it with the auditor's assigned periods. The id is set only when it names a period
// in the caller's tenant (tenancymw put the tenant on the request context,
// and periods.Get reads under RLS); a malformed body, a non-UUID id, or an
// unknown or other-tenant period leaves the attribute unset, and the rule
// denies. POST /v1/audit-notes/{id}/finding-events takes the stored note's
// period (findingNoteAttrs). Every other request gets no attributes.
//
// The body is read up to maxPeriodPeekBytes and then put back in front of
// the unread remainder, so the handler decodes the same bytes.
func PeriodResourceAttrs(periods periodGetter, noteStore noteGetter) func(*http.Request) (map[string]any, error) {
	return func(r *http.Request) (map[string]any, error) {
		write := r.Method == http.MethodPost && r.URL.Path == "/v1/audit-notes" && r.Body != nil
		read := r.Method == http.MethodGet &&
			(r.URL.Path == "/v1/audit-notes" || r.URL.Path == "/v1/audit-notes/thread")
		if !write && !read {
			return findingNoteAttrs(r, noteStore)
		}
		// No tenant means no credential: the decision default-denies, and
		// there is no tenant to look the period up in.
		if _, err := tenancy.TenantFromContext(r.Context()); err != nil {
			return nil, nil
		}
		var raw string
		if read {
			// The first value, as the handlers read it.
			raw = r.URL.Query().Get("audit_period_id")
		} else {
			peek, err := authzmw.PeekBody(r, maxPeriodPeekBytes)
			if err != nil {
				return nil, fmt.Errorf("audit-notes period attrs: read body: %w", err)
			}
			var req struct {
				AuditPeriodID string `json:"audit_period_id"`
			}
			if json.Unmarshal(peek, &req) != nil {
				return nil, nil
			}
			raw = req.AuditPeriodID
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, nil
		}
		if _, err := periods.Get(r.Context(), id); err != nil {
			if errors.Is(err, period.ErrNotFound) {
				return nil, nil
			}
			return nil, fmt.Errorf("audit-notes period attrs: get period: %w", err)
		}
		return map[string]any{"audit_period_id": id.String()}, nil
	}
}
