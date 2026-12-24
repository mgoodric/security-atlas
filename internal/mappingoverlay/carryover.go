package mappingoverlay

// Carrying mappings to a corrected version of the organisation's own
// framework (#3349).
//
// A version is never edited: a correction is uploaded as a new version, and
// mappings stay on the version they were made on. A writer of the tenant may
// then copy the active mappings of an earlier version onto the current one.
// PlanCarryOver sorts them by what happened to their requirement's code, and
// CarryOver writes the ones the caller chose, through create, so each copy
// gets the rules and the audit row of any other mapping. The earlier
// version's mappings stay as they are.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

var (
	// ErrCarryVersions: the two versions are not two versions of one
	// framework of the caller's organisation. A bundled, another tenant's
	// and an unknown version are all this.
	ErrCarryVersions = errors.New("mapping overlay: no such pair of versions of your own framework")
	// ErrCarryNotCurrent: mappings are carried onto the current version only.
	ErrCarryNotCurrent = errors.New("mapping overlay: this version is not the framework's current one")
	// ErrCarryChanged: the mappings or versions changed since the plan.
	ErrCarryChanged = errors.New("mapping overlay: the mappings changed since you looked; check the list and confirm again")
)

// CarriedRequirement is a requirement of the earlier version whose text the
// new version changed, or whose code it no longer has, with its mappings.
type CarriedRequirement struct {
	Code  string
	Title string
	Body  string
	// Set on a changed requirement: the text in the new version.
	NewTitle string
	NewBody  string
	// Mappings are the active ones not yet on the new version.
	Mappings []Edge
}

// CarryPlan is what carrying From's mappings onto To would do.
type CarryPlan struct {
	Framework   string
	FromID      uuid.UUID
	FromVersion string
	ToID        uuid.UUID
	ToVersion   string
	// Unchanged are mappings of requirements with the same code, title and
	// description in both versions.
	Unchanged []Edge
	// Changed and Gone list every such requirement, mapped or not.
	Changed []CarriedRequirement
	Gone    []CarriedRequirement
	// Present are mappings whose requirement code and anchor the new version
	// already maps.
	Present []Edge
	// Digest identifies this answer; CarryOver restates it.
	Digest string
}

// carryable are the ids CarryOver accepts.
func (p *CarryPlan) carryable() map[uuid.UUID]Edge {
	out := map[uuid.UUID]Edge{}
	for _, e := range p.Unchanged {
		out[e.ID] = e
	}
	for _, r := range p.Changed {
		for _, e := range r.Mappings {
			out[e.ID] = e
		}
	}
	return out
}

func (p *CarryPlan) digest() string {
	ids := func(es []Edge) []string {
		out := make([]string, len(es))
		for i, e := range es {
			out[i] = e.ID.String()
		}
		return out
	}
	reqs := func(rs []CarriedRequirement) [][]string {
		out := make([][]string, len(rs))
		for i, r := range rs {
			out[i] = append([]string{r.Code}, ids(r.Mappings)...)
		}
		return out
	}
	raw, _ := json.Marshal([]any{ // strings only: cannot fail
		p.FromID.String(), p.ToID.String(), ids(p.Unchanged), reqs(p.Changed), reqs(p.Gone), ids(p.Present),
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PlanCarryOver reports what could be carried onto toID. fromID uuid.Nil
// takes the newest other version of the framework that has mappings; the
// plan is nil when there is none. It writes nothing.
func (s *Store) PlanCarryOver(ctx context.Context, toID, fromID uuid.UUID) (*CarryPlan, error) {
	var out *CarryPlan
	err := s.inRawTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		var err error
		out, err = planCarry(ctx, tx, tenantID, toID, fromID, false)
		return err
	})
	return out, err
}

// CarryOver copies the chosen mappings of fromID onto toID, all or none.
// digest must be the plan the caller was shown.
func (s *Store) CarryOver(ctx context.Context, fromID, toID uuid.UUID, edgeIDs []uuid.UUID, digest, actor string) ([]Edge, error) {
	if fromID == uuid.Nil || toID == uuid.Nil {
		return nil, ErrCarryVersions
	}
	if len(edgeIDs) == 0 {
		return nil, &InvalidEdgeError{Reason: "choose at least one mapping to carry over"}
	}
	if actor == "" {
		return nil, errors.New("mapping overlay: carry over has no actor")
	}
	var out []Edge
	err := s.inRawTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		plan, err := planCarry(ctx, tx, tenantID, toID, fromID, true)
		if err != nil {
			return err
		}
		if plan.Digest != digest {
			return ErrCarryChanged
		}
		open := plan.carryable()
		q := dbx.New(tx)
		for _, id := range edgeIDs {
			from, ok := open[id]
			if !ok {
				return &InvalidEdgeError{Reason: "a chosen mapping is not one that can be carried over, or is listed twice"}
			}
			delete(open, id)
			edge, err := create(ctx, q, tenantID, NewEdge{
				Framework:        from.Framework,
				FrameworkVersion: plan.ToVersion,
				RequirementCode:  from.RequirementCode,
				SCFRelease:       from.SCFRelease,
				AnchorCode:       from.AnchorCode,
				RelationshipType: from.RelationshipType,
				Strength:         from.Strength,
				Rationale:        from.Rationale,
				SourceRef:        from.SourceRef,
				CarriedFrom:      from.ID.String(),
			}, actor)
			if err != nil {
				return err
			}
			out = append(out, edge)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type carryVersion struct {
	id      uuid.UUID
	version string
	current bool
}

// planCarry reads the plan. lock holds the framework, its versions and the
// source mappings until the transaction ends, in the order a rename or
// removal locks them (#3327), so neither runs beside the copy.
func planCarry(ctx context.Context, tx pgx.Tx, tenantID, toID, fromID uuid.UUID, lock bool) (*CarryPlan, error) {
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	var frameworkID uuid.UUID
	var slug string
	err := tx.QueryRow(ctx, `
		SELECT id, slug FROM frameworks
		 WHERE tenant_id = $1
		   AND id = (SELECT framework_id FROM framework_versions WHERE tenant_id = $1 AND id = $2)`+forUpdate,
		tenantID, toID).Scan(&frameworkID, &slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCarryVersions
	}
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: read framework: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT id, version, status = 'current' FROM framework_versions
		 WHERE tenant_id = $1 AND framework_id = $2
		 ORDER BY id`+forUpdate, tenantID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: read versions: %w", err)
	}
	versions, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (carryVersion, error) {
		var v carryVersion
		return v, r.Scan(&v.id, &v.version, &v.current)
	})
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: read versions: %w", err)
	}
	find := func(id uuid.UUID) (carryVersion, bool) {
		i := slices.IndexFunc(versions, func(v carryVersion) bool { return v.id == id })
		if i < 0 {
			return carryVersion{}, false
		}
		return versions[i], true
	}
	to, ok := find(toID)
	if !ok {
		return nil, ErrCarryVersions
	}
	if !to.current {
		return nil, ErrCarryNotCurrent
	}
	if fromID == uuid.Nil {
		err := tx.QueryRow(ctx, `
			SELECT v.id FROM framework_versions v
			 WHERE v.tenant_id = $1 AND v.framework_id = $2 AND v.id <> $3
			   AND EXISTS (SELECT 1 FROM framework_requirements r
			                 JOIN fw_to_scf_overlay_edges e ON e.framework_requirement_id = r.id
			                WHERE r.framework_version_id = v.id AND e.tenant_id = $1 AND e.status = 'active')
			 ORDER BY v.created_at DESC, v.id
			 LIMIT 1`, tenantID, frameworkID, toID).Scan(&fromID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("mapping overlay: find the earlier version: %w", err)
		}
	}
	from, ok := find(fromID)
	if !ok || from.id == to.id {
		return nil, ErrCarryVersions
	}
	if lock {
		// A retire in flight finishes first, or waits for this copy.
		if _, err := tx.Exec(ctx, `
			SELECT e.id FROM fw_to_scf_overlay_edges e
			  JOIN framework_requirements r ON r.id = e.framework_requirement_id
			 WHERE e.tenant_id = $1 AND e.status = 'active' AND r.framework_version_id = $2
			 ORDER BY e.id
			   FOR SHARE OF e`, tenantID, from.id); err != nil {
			return nil, fmt.Errorf("mapping overlay: lock the mappings: %w", err)
		}
	}

	oldReqs, err := requirementsOf(ctx, tx, tenantID, from.id)
	if err != nil {
		return nil, err
	}
	newReqs, err := requirementsOf(ctx, tx, tenantID, to.id)
	if err != nil {
		return nil, err
	}
	byCode := map[string]CarriedRequirement{}
	for _, r := range newReqs {
		byCode[r.Code] = r
	}
	edges, err := dbx.New(tx).ListOverlayEdges(ctx, dbx.ListOverlayEdgesParams{
		TenantID: pgUUID(tenantID), FrameworkSlug: &slug, Status: optional(StatusActive),
	})
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: list: %w", err)
	}
	mapped := map[string][]Edge{} // the earlier version's, by code
	present := map[[2]string]bool{}
	for _, row := range edges {
		e := edgeFromView(dbx.GetOverlayEdgeViewRow(row))
		switch e.FrameworkVersion {
		case from.version:
			mapped[e.RequirementCode] = append(mapped[e.RequirementCode], e)
		case to.version:
			present[[2]string{e.RequirementCode, e.SCFAnchorID.String()}] = true
		}
	}

	p := &CarryPlan{
		Framework: slug, FromID: from.id, FromVersion: from.version, ToID: to.id, ToVersion: to.version,
		Unchanged: []Edge{}, Changed: []CarriedRequirement{}, Gone: []CarriedRequirement{}, Present: []Edge{},
	}
	for _, old := range oldReqs {
		now, kept := byCode[old.Code]
		open := []Edge{}
		ms := mapped[old.Code]
		slices.SortFunc(ms, func(a, b Edge) int {
			return strings.Compare(a.AnchorCode+" "+a.SCFRelease+" "+a.ID.String(), b.AnchorCode+" "+b.SCFRelease+" "+b.ID.String())
		})
		for _, e := range ms {
			if present[[2]string{e.RequirementCode, e.SCFAnchorID.String()}] {
				p.Present = append(p.Present, e)
			} else {
				open = append(open, e)
			}
		}
		old.Mappings = open
		switch {
		case !kept:
			p.Gone = append(p.Gone, old)
		case now.Title != old.Title || now.Body != old.Body:
			old.NewTitle, old.NewBody = now.Title, now.Body
			p.Changed = append(p.Changed, old)
		default:
			p.Unchanged = append(p.Unchanged, open...)
		}
	}
	p.Digest = p.digest()
	return p, nil
}

func requirementsOf(ctx context.Context, tx pgx.Tx, tenantID, versionID uuid.UUID) ([]CarriedRequirement, error) {
	rows, err := tx.Query(ctx, `
		SELECT code, title, COALESCE(body, '') FROM framework_requirements
		 WHERE tenant_id = $1 AND framework_version_id = $2
		 ORDER BY code`, tenantID, versionID)
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: read requirements: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CarriedRequirement, error) {
		var c CarriedRequirement
		return c, r.Scan(&c.Code, &c.Title, &c.Body)
	})
	if err != nil {
		return nil, fmt.Errorf("mapping overlay: read requirements: %w", err)
	}
	return out, nil
}
