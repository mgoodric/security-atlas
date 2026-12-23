package control

// Settling a control that has no SCF anchor (#3215): a person either picks
// an anchor or confirms that no SCF control fits. Both write a superseding
// control revision through the upload path, as a re-uploaded bundle would
// (a fit change always versions, #2023), so the downloaded bundle carries
// the choice.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

// maxAnchorFitNote caps an anchor fit note, in characters.
const maxAnchorFitNote = 2000

var (
	// ErrAlreadyMapped: the control has an anchor already.
	ErrAlreadyMapped = errors.New("control: the control is already mapped to an SCF anchor")
	// ErrAlreadySettled: nothing-fits was asked for a control that is not
	// "not mapped yet".
	ErrAlreadySettled = errors.New("control: someone already decided this control's mapping")
	// ErrAnchorChoiceRequired: an SCF code and its release were not both
	// given.
	ErrAnchorChoiceRequired = errors.New("control: scf_id (an SCF code) and scf_release are both required")
	// ErrFitRequired: a picked anchor came without saying how well it fits.
	ErrFitRequired = errors.New("control: anchor_fit is required: exact, or partial with a note saying what the anchor misses")
	// ErrFitNoteRequired: nothing-fits needs a note.
	ErrFitNoteRequired = errors.New("control: a note saying why no SCF control fits is required")
	// ErrSCFReleaseNotCurrent: the anchor was picked from a release that is
	// not the current one, so it would earn no framework credit.
	ErrSCFReleaseNotCurrent = errors.New("control: that SCF release is no longer current; reload and pick again")
	// ErrFitNoteTooLong: the note exceeds maxAnchorFitNote.
	ErrFitNoteTooLong = fmt.Errorf("control: the note exceeds %d characters", maxAnchorFitNote)
	// ErrNoStoredBundle: the row was never uploaded as a bundle, so there is
	// no control.yaml to revise.
	ErrNoStoredBundle = errors.New("control: the control has no stored bundle to revise")
)

// SettleResult is the revision a choice wrote.
type SettleResult struct {
	ControlID    uuid.UUID `json:"control_id"`
	SupersededID uuid.UUID `json:"superseded_id"`
	Version      int32     `json:"version"`
	AnchorFit    string    `json:"anchor_fit"`
	SCFID        string    `json:"scf_id,omitempty"`
	SCFRelease   string    `json:"scf_release,omitempty"`
}

// MapToAnchor anchors an unanchored control on the SCF code scfID of the
// current release scfRelease, with the fit a person stated: exact, or partial
// with a note saying what the anchor misses. There is no default. decidedBy is
// recorded as the revision's uploader.
func (s *Store) MapToAnchor(ctx context.Context, id uuid.UUID, scfID, scfRelease, fit, note, decidedBy string) (SettleResult, error) {
	scfID, scfRelease = strings.TrimSpace(scfID), strings.TrimSpace(scfRelease)
	note = strings.TrimSpace(note)
	if _, err := uuid.Parse(scfID); err == nil || scfID == "" || scfRelease == "" {
		return SettleResult{}, ErrAnchorChoiceRequired
	}
	set := map[string]string{"scf_anchor_id": scfID, "scf_release": scfRelease, "anchor_fit": fit}
	drop := []string{"anchor_fit_note"}
	switch {
	case fit != AnchorFitExact && fit != AnchorFitPartial:
		return SettleResult{}, ErrFitRequired
	case len([]rune(note)) > maxAnchorFitNote:
		return SettleResult{}, ErrFitNoteTooLong
	case fit == AnchorFitPartial:
		// The manifest validation requires the note.
		set["anchor_fit_note"], drop = note, nil
	}
	return s.settle(ctx, id, decidedBy, func(string) error { return nil }, set, drop)
}

// ConfirmNoFit records that no SCF control fits a not-mapped-yet control:
// anchor_fit: none with the note.
func (s *Store) ConfirmNoFit(ctx context.Context, id uuid.UUID, note, decidedBy string) (SettleResult, error) {
	note = strings.TrimSpace(note)
	switch {
	case note == "":
		return SettleResult{}, ErrFitNoteRequired
	case len([]rune(note)) > maxAnchorFitNote:
		return SettleResult{}, ErrFitNoteTooLong
	}
	return s.settle(ctx, id, decidedBy,
		func(fit string) error {
			if fit != AnchorFitNotMapped {
				return ErrAlreadySettled
			}
			return nil
		},
		map[string]string{"anchor_fit": AnchorFitNone, "anchor_fit_note": note},
		[]string{"scf_anchor_id", "scf_release"})
}

// settle locks the active unanchored control id, rewrites its stored
// control.yaml and uploads it as the superseding revision. The row lock
// makes a second choice for the same control wait and then find it
// superseded (ErrControlChangedConcurrently).
func (s *Store) settle(ctx context.Context, id uuid.UUID, decidedBy string,
	allowed func(fit string) error, set map[string]string, drop []string,
) (SettleResult, error) {
	if strings.TrimSpace(decidedBy) == "" {
		return SettleResult{}, errors.New("control: a deciding person is required")
	}
	var out SettleResult
	err := s.inPgxTx(ctx, func(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
		var manifest, description, fit string
		var anchor *uuid.UUID
		var superseded bool
		err := tx.QueryRow(ctx, `
			SELECT bundle_manifest_yaml, description, anchor_fit, scf_anchor_id, superseded_by IS NOT NULL
			FROM controls
			WHERE tenant_id = $1 AND id = $2
			FOR UPDATE`, tenantID, id).Scan(&manifest, &description, &fit, &anchor, &superseded)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrControlNotFound
		}
		if err != nil {
			return fmt.Errorf("control: lock control: %w", err)
		}
		switch {
		case superseded:
			return ErrControlChangedConcurrently
		case anchor != nil:
			return ErrAlreadyMapped
		case strings.TrimSpace(manifest) == "":
			return ErrNoStoredBundle
		}
		if err := allowed(fit); err != nil {
			return err
		}
		if release := set["scf_release"]; release != "" {
			if err := requireCurrentSCFRelease(ctx, tx, release); err != nil {
				return err
			}
		}
		raw, err := rewriteManifest([]byte(manifest), set, drop)
		if err != nil {
			return err
		}
		bundle, err := FinalizeBundleForHTTP(raw)
		if err != nil {
			return fmt.Errorf("control: rebuild manifest: %w", err)
		}
		// The stored manifest holds the YAML only; the row's description
		// also carries any DESCRIPTION.md text, so keep it.
		bundle.Manifest.Description = description
		res, err := UploadTx(ctx, tx, bundle, decidedBy)
		if err != nil {
			return err
		}
		if res.SupersededID != id {
			return ErrControlChangedConcurrently
		}
		out = SettleResult{
			ControlID: res.ControlID, SupersededID: res.SupersededID, Version: res.Version,
			AnchorFit: bundle.Manifest.AnchorFitOrDefault(),
			SCFID:     bundle.Manifest.SCFAnchorID, SCFRelease: res.SCFRelease,
		}
		return insertAnchorChoiceAudit(ctx, tx, tenantID, decidedBy, bundle.Manifest.AnchorFitNote, out)
	})
	return out, err
}

// requireCurrentSCFRelease refuses a release other than the newest current one,
// the release the suggestions are drawn from.
func requireCurrentSCFRelease(ctx context.Context, tx pgx.Tx, release string) error {
	var current string
	err := tx.QueryRow(ctx, `
		SELECT fv.version
		FROM framework_versions fv
		JOIN frameworks f ON f.id = fv.framework_id
		WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.status = 'current'
		ORDER BY fv.created_at DESC
		LIMIT 1`).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSCFReleaseNotCurrent
	}
	if err != nil {
		return fmt.Errorf("control: read current SCF release: %w", err)
	}
	if current != release {
		return ErrSCFReleaseNotCurrent
	}
	return nil
}

// insertAnchorChoiceAudit appends the choice to the audit log, in the choice's
// own transaction.
func insertAnchorChoiceAudit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor, note string, r SettleResult) error {
	action := "mapped"
	if r.AnchorFit == AnchorFitNone {
		action = "no_fit"
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO control_anchor_choice_audit_log
		  (tenant_id, actor, action, old_control_id, new_control_id, anchor_fit, anchor_fit_note, scf_id, scf_release)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''))`,
		tenantID, actor, action, r.SupersededID, r.ControlID, r.AnchorFit, note, r.SCFID, r.SCFRelease); err != nil {
		return fmt.Errorf("control: write anchor choice audit row: %w", err)
	}
	return nil
}

// rewriteManifest returns the control.yaml with the keys of set assigned as
// strings and the keys of drop removed, every other key left as it was.
func rewriteManifest(raw []byte, set map[string]string, drop []string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("control: parse stored manifest: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("control: stored manifest is not a YAML mapping")
	}
	m := doc.Content[0]
	index := func(key string) int {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return i
			}
		}
		return -1
	}
	for _, key := range drop {
		if i := index(key); i >= 0 {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
		}
	}
	for _, key := range []string{"scf_anchor_id", "scf_release", "anchor_fit", "anchor_fit_note"} {
		value, ok := set[key]
		if !ok {
			continue
		}
		node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
		if i := index(key); i >= 0 {
			m.Content[i+1] = node
			continue
		}
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, node)
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, fmt.Errorf("control: write manifest: %w", err)
	}
	return out, nil
}
