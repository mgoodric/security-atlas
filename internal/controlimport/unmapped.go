package controlimport

// Unanchored controls (#3215): the tenant's controls that are not mapped
// yet, and the same crosswalk and keyword anchor suggestions the control
// import gives a staged row.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/control"
)

// ErrControlMapped: suggestions were asked for a control that has an anchor.
var ErrControlMapped = errors.New("controlimport: the control is already mapped")

// UnmappedControl is one current control with no SCF anchor. A tested-under
// criterion with an empty RequirementID names none in its framework's
// current version.
type UnmappedControl struct {
	ID           string            `json:"id"`
	BundleID     string            `json:"bundle_id"`
	Version      int32             `json:"version"`
	Title        string            `json:"title"`
	OrgControlID string            `json:"org_control_id"`
	AnchorFit    string            `json:"anchor_fit"`
	TestedUnder  []TestedCriterion `json:"tested_under"`

	description string
}

// TestedCriterion is one tested-under reference of a control.
type TestedCriterion struct {
	Framework     string `json:"framework"`
	Code          string `json:"code"`
	RequirementID string `json:"requirement_id"`
}

// ControlSuggestions is one control with its ranked anchor candidates, drawn
// from SCFRelease. SCFRelease is empty when no current SCF release exists.
type ControlSuggestions struct {
	Control    UnmappedControl `json:"control"`
	SCFRelease string          `json:"scf_release"`
	Candidates []Candidate     `json:"candidates"`
}

// ListUnmapped returns every current control that is not mapped yet.
func (s *Store) ListUnmapped(ctx context.Context) ([]UnmappedControl, error) {
	var out []UnmappedControl
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID string) error {
		var err error
		out, err = readUnanchored(ctx, tx, `
			AND anchor_fit = $2 ORDER BY bundle_id, id`, tenantID, control.AnchorFitNotMapped)
		return err
	})
	return out, err
}

// SuggestForControl returns the anchor candidates of one current unanchored
// control, not mapped yet or confirmed as having no fit.
func (s *Store) SuggestForControl(ctx context.Context, id uuid.UUID) (ControlSuggestions, error) {
	var found []UnmappedControl
	err := s.inTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID string) error {
		var err error
		if found, err = readUnanchored(ctx, tx, `AND id = $2`, tenantID, id); err != nil || len(found) > 0 {
			return err
		}
		var mapped bool
		err = tx.QueryRow(ctx, `
			SELECT scf_anchor_id IS NOT NULL FROM controls
			WHERE tenant_id = $1::uuid AND id = $2 AND superseded_by IS NULL`, tenantID, id).Scan(&mapped)
		if errors.Is(err, pgx.ErrNoRows) {
			return control.ErrControlNotFound
		}
		if err != nil {
			return fmt.Errorf("controlimport: read control: %w", err)
		}
		return ErrControlMapped
	})
	if err != nil {
		return ControlSuggestions{}, err
	}
	c := found[0]
	out := ControlSuggestions{Control: c, Candidates: []Candidate{}}
	release, ok, err := s.ResolveSCFRelease(ctx)
	if err != nil || !ok {
		return out, err
	}
	tested := make([]Requirement, len(c.TestedUnder))
	for i, t := range c.TestedUnder {
		tested[i] = Requirement{Code: t.Code, RequirementID: t.RequirementID}
	}
	rows, err := computeSuggestions(ctx, s, release.VersionID, []BatchControl{{
		ID: c.ID, ExternalID: c.OrgControlID, Title: c.Title, Description: c.description, TestedUnder: tested,
	}})
	if err != nil {
		return ControlSuggestions{}, err
	}
	out.SCFRelease, out.Candidates = release.Version, rows[0].Candidates
	return out, nil
}

// readUnanchored reads the tenant's current controls with no anchor that
// match where, which follows the query's WHERE clause.
func readUnanchored(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]UnmappedControl, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, bundle_id, version, title, description, anchor_fit, external_refs
		FROM controls
		WHERE tenant_id = $1::uuid AND superseded_by IS NULL AND scf_anchor_id IS NULL `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("controlimport: list unmapped controls: %w", err)
	}
	defer rows.Close()
	out := []UnmappedControl{}
	for rows.Next() {
		c := UnmappedControl{TestedUnder: []TestedCriterion{}}
		var raw []byte
		if err := rows.Scan(&c.ID, &c.BundleID, &c.Version, &c.Title, &c.description, &c.AnchorFit, &raw); err != nil {
			return nil, fmt.Errorf("controlimport: scan unmapped control: %w", err)
		}
		var refs []control.ExternalRef
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &refs); err != nil {
				return nil, fmt.Errorf("controlimport: decode external_refs: %w", err)
			}
		}
		for _, r := range refs {
			switch {
			case r.Kind == control.ExternalRefKindTestedUnder:
				c.TestedUnder = append(c.TestedUnder, TestedCriterion{Framework: r.System, Code: r.ID})
			case r.System == OrgControlRefSystem && c.OrgControlID == "":
				c.OrgControlID = r.ID
			}
		}
		// A hand-written bundle may carry no organisation reference.
		if c.OrgControlID == "" {
			c.OrgControlID = c.BundleID
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("controlimport: list unmapped controls: %w", err)
	}
	rows.Close()
	return out, resolveTested(ctx, tx, out)
}

// resolveTested fills each criterion's requirement id by the audited-under
// report's rule: a global framework's current version.
func resolveTested(ctx context.Context, tx pgx.Tx, controls []UnmappedControl) error {
	var slugs, codes []string
	for _, c := range controls {
		for _, t := range c.TestedUnder {
			slugs, codes = append(slugs, t.Framework), append(codes, t.Code)
		}
	}
	if len(slugs) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT f.slug, r.code, r.id::text
		FROM unnest($1::text[], $2::text[]) AS want(slug, code)
		JOIN frameworks f             ON f.slug = want.slug AND f.tenant_id IS NULL
		JOIN framework_versions fv    ON fv.framework_id = f.id AND fv.tenant_id IS NULL AND fv.status = 'current'
		JOIN framework_requirements r ON r.framework_version_id = fv.id AND r.code = want.code
	`, slugs, codes)
	if err != nil {
		return fmt.Errorf("controlimport: resolve tested-under criteria: %w", err)
	}
	defer rows.Close()
	ids := map[[2]string]string{}
	for rows.Next() {
		var slug, code, id string
		if err := rows.Scan(&slug, &code, &id); err != nil {
			return fmt.Errorf("controlimport: scan criterion: %w", err)
		}
		ids[[2]string{slug, code}] = id
	}
	for i := range controls {
		for j, t := range controls[i].TestedUnder {
			controls[i].TestedUnder[j].RequirementID = ids[[2]string{t.Framework, t.Code}]
		}
	}
	return rows.Err()
}
