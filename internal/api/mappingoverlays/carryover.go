package mappingoverlays

// Carrying mappings to a corrected version of your own framework (#3349):
//
//	GET  /v1/mapping-overlays/carry-over?to={version id}[&from={version id}]
//	POST /v1/mapping-overlays/carry-over  {"from","to","digest","mapping_ids"}
//
// Admin or GRC engineer only, as for every other write of a mapping. The
// POST is a decision to add mappings, like loading them from a file.

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	"github.com/mgoodric/security-atlas/internal/api/httpresp"
	"github.com/mgoodric/security-atlas/internal/api/people"
	"github.com/mgoodric/security-atlas/internal/mappingoverlay"
)

type carriedRequirementWire struct {
	Code     string     `json:"code"`
	Title    string     `json:"title"`
	Body     string     `json:"description"`
	NewTitle string     `json:"new_title,omitempty"`
	NewBody  string     `json:"new_description,omitempty"`
	Mappings []edgeWire `json:"mappings"`
}

type carrySourceWire struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Mappings int    `json:"mappings"`
}

type carryPlanWire struct {
	FromID      string                   `json:"from"`
	FromVersion string                   `json:"from_version"`
	ToID        string                   `json:"to"`
	ToVersion   string                   `json:"to_version"`
	Unchanged   []edgeWire               `json:"unchanged"`
	Changed     []carriedRequirementWire `json:"changed"`
	Gone        []carriedRequirementWire `json:"gone"`
	Present     []edgeWire               `json:"already_mapped"`
	Sources     []carrySourceWire        `json:"sources"`
	Digest      string                   `json:"digest"`
}

func edgesWire(es []mappingoverlay.Edge, dir *people.Directory) []edgeWire {
	out := make([]edgeWire, len(es))
	for i, e := range es {
		out[i] = wireFrom(e, dir)
	}
	return out
}

func carriedWire(rs []mappingoverlay.CarriedRequirement, dir *people.Directory) []carriedRequirementWire {
	out := make([]carriedRequirementWire, len(rs))
	for i, r := range rs {
		out[i] = carriedRequirementWire{
			Code: r.Code, Title: r.Title, Body: r.Body, NewTitle: r.NewTitle, NewBody: r.NewBody,
			Mappings: edgesWire(r.Mappings, dir),
		}
	}
	return out
}

// CarryOverPlan handles GET /v1/mapping-overlays/carry-over. carry_over is
// null when no earlier version has mappings. It writes nothing.
func (h *Handler) CarryOverPlan(w http.ResponseWriter, r *http.Request) {
	if !requireOverlayWrite(w, r) || !requireTenant(w, r) {
		return
	}
	to, err := uuid.Parse(r.URL.Query().Get("to"))
	if err != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "to must be a framework version id")
		return
	}
	from := uuid.Nil
	if raw := r.URL.Query().Get("from"); raw != "" {
		if from, err = uuid.Parse(raw); err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "from must be a framework version id")
			return
		}
	}
	plan, err := h.store.PlanCarryOver(r.Context(), to, from)
	if err != nil {
		writeErr(w, r, "plan mapping carry-over", err)
		return
	}
	if plan == nil {
		httpresp.WriteJSON(w, http.StatusOK, map[string]any{"carry_over": nil})
		return
	}
	dir, err := h.directory(r)
	if err != nil {
		httperr.WriteInternal(w, r, "name overlay authors", err)
		return
	}
	sources := make([]carrySourceWire, len(plan.Sources))
	for i, s := range plan.Sources {
		sources[i] = carrySourceWire{ID: s.ID.String(), Version: s.Version, Mappings: s.Mappings}
	}
	httpresp.WriteJSON(w, http.StatusOK, map[string]any{"carry_over": carryPlanWire{
		Sources: sources,
		FromID:  plan.FromID.String(), FromVersion: plan.FromVersion,
		ToID: plan.ToID.String(), ToVersion: plan.ToVersion,
		Unchanged: edgesWire(plan.Unchanged, dir), Changed: carriedWire(plan.Changed, dir),
		Gone: carriedWire(plan.Gone, dir), Present: edgesWire(plan.Present, dir), Digest: plan.Digest,
	}})
}

type carryReq struct {
	From       string   `json:"from"`
	To         string   `json:"to"`
	Digest     string   `json:"digest"`
	MappingIDs []string `json:"mapping_ids"`
}

// maxCarryBytes bounds the confirm body: ids only.
const maxCarryBytes = 1 << 20

// CarryOver handles POST /v1/mapping-overlays/carry-over.
func (h *Handler) CarryOver(w http.ResponseWriter, r *http.Request) {
	if !requireOverlayWrite(w, r) || !requireTenant(w, r) {
		return
	}
	actor, ok := actorFrom(w, r)
	if !ok {
		return
	}
	var req carryReq
	r.Body = http.MaxBytesReader(w, r.Body, maxCarryBytes)
	if !decodeStrict(w, r, &req) {
		return
	}
	from, errFrom := uuid.Parse(req.From)
	to, errTo := uuid.Parse(req.To)
	if errFrom != nil || errTo != nil {
		httpresp.WriteError(w, http.StatusBadRequest, "from and to must be framework version ids")
		return
	}
	ids := make([]uuid.UUID, len(req.MappingIDs))
	for i, raw := range req.MappingIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpresp.WriteError(w, http.StatusBadRequest, "mapping_ids must be UUIDs")
			return
		}
		ids[i] = id
	}
	edges, err := h.store.CarryOver(r.Context(), from, to, ids, req.Digest, actor)
	if err != nil {
		writeErr(w, r, "carry mappings over", err)
		return
	}
	httpresp.WriteJSON(w, http.StatusCreated, map[string]any{
		"created": edgesWire(edges, h.writtenDirectory(r)),
	})
}
