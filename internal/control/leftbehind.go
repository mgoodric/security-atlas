package control

// Links left behind on superseded control versions (#3254, #3373). Every path
// that replaces a control reports them, and the control's versions read does
// too, so the notice outlives the response that first carried it.

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// LinksLeftBehind is what carry-forward would still move from the superseded
// versions of one bundle to its active version.
type LinksLeftBehind struct {
	Owners     int64 `json:"owners"`
	Risks      int64 `json:"risks"`
	Exceptions int64 `json:"exceptions"`
	// CarryForwardPath is the path of the newest version in Versions, or of
	// the newest superseded version when nothing is left. Empty when the
	// bundle has no superseded version.
	CarryForwardPath string `json:"carry_forward_path,omitempty"`
	// Versions are the superseded versions that still hold something, newest
	// first. Carrying them forward in this order keeps the newest owner.
	Versions []SupersededVersionLinks `json:"versions"`
}

// SupersededVersionLinks is one superseded version's share. CarryForwardPath
// is the POST that moves it (tenant admin).
type SupersededVersionLinks struct {
	ControlID        uuid.UUID `json:"control_id"`
	Version          int32     `json:"version"`
	Owners           int64     `json:"owners"`
	Risks            int64     `json:"risks"`
	Exceptions       int64     `json:"exceptions"`
	CarryForwardPath string    `json:"carry_forward_path"`
}

func carryForwardPath(id uuid.UUID) string {
	return "/v1/controls/" + id.String() + "/carry-forward"
}

// ReadLinksLeftBehind counts for the bundle of controlID, any of its versions,
// inside the caller's tenant transaction.
func ReadLinksLeftBehind(ctx context.Context, q *dbx.Queries, tenantID, controlID uuid.UUID) (LinksLeftBehind, error) {
	out := LinksLeftBehind{Versions: []SupersededVersionLinks{}}
	rows, err := q.ListSupersededControlLinks(ctx, dbx.ListSupersededControlLinksParams{
		TenantID:  pgUUID(tenantID),
		ControlID: pgUUID(controlID),
	})
	if err != nil {
		return out, fmt.Errorf("count superseded control links: %w", err)
	}
	for _, r := range rows {
		id := uuid.UUID(r.ID.Bytes)
		if out.CarryForwardPath == "" {
			out.CarryForwardPath = carryForwardPath(id)
		}
		if r.Owners == 0 && r.Risks == 0 && r.Exceptions == 0 {
			continue
		}
		if len(out.Versions) == 0 {
			out.CarryForwardPath = carryForwardPath(id)
		}
		out.Owners += r.Owners
		out.Risks += r.Risks
		out.Exceptions += r.Exceptions
		out.Versions = append(out.Versions, SupersededVersionLinks{
			ControlID: id, Version: r.Version,
			Owners: r.Owners, Risks: r.Risks, Exceptions: r.Exceptions,
			CarryForwardPath: carryForwardPath(id),
		})
	}
	return out, nil
}
