package frameworkimport

// #3327: rename or remove a framework the organisation uploaded, while
// nothing uses it. Every write holds the framework and its versions FOR
// UPDATE before it looks for uses, so a writer that would start using one
// waits: on its foreign key to a version, or in the triggers of migration
// 20261354000000 for the two uses that have no foreign key. A custom mapping
// references a requirement, not a version: the overlay delete guard
// (20261237000000) refuses the removal if one appears after the check.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// maxUseNames bounds the names listed per kind of use; Count is the total.
const maxUseNames = 10

var (
	ErrNotFound  = errors.New("framework not found")
	ErrNameTaken = errors.New("you already have a framework with this name; choose another")
	ErrConfirm   = errors.New("confirm the removal by restating what is being removed")
	ErrBusy      = errors.New("this framework came into use while you were changing it; reload and try again")
	ErrChanged   = errors.New("this framework changed since you looked; check what goes with it and confirm again")
)

// Use is one kind of record that uses a framework.
type Use struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
	// Names lists up to maxUseNames of them.
	Names []string `json:"names"`
}

// Removal describes what removing a framework or one version would do.
type Removal struct {
	Framework string `json:"framework"`
	// Confirm is what the caller restates to remove.
	Confirm string `json:"confirm"`
	// Digest identifies what this answer listed; the removal restates it.
	Digest          string   `json:"digest"`
	WholeFramework  bool     `json:"whole_framework"`
	Versions        []string `json:"versions"`
	Requirements    int      `json:"requirements"`
	RetiredMappings int      `json:"retired_mappings"`
	Targets         int      `json:"targets"`
	// NewCurrent is the version that becomes current, when the current one
	// is removed and another remains.
	NewCurrent string `json:"new_current,omitempty"`
	Uses       []Use  `json:"uses"`
	// WayOut says what the caller can do when Uses is not empty.
	WayOut string `json:"way_out,omitempty"`
}

// InUseError refuses a rename or removal and says what uses the framework.
type InUseError struct{ Removal Removal }

func (e *InUseError) Error() string {
	return "this framework is in use, so it can't be renamed or removed"
}

type useKind struct {
	kind string
	// undo says how the organisation ends this use; "" when it can't.
	undo string
	// bySlug uses follow the framework's current version by slug, so they
	// hold the whole framework and its current version.
	bySlug bool
	// query selects one name per use. $1 is the tenant; $2 is the version
	// ids, or the slug for a bySlug kind.
	query string
}

var useKinds = []useKind{
	{kind: "controls", undo: "have an admin upload each listed control's bundle again without the reference", bySlug: true, query: `
		SELECT COALESCE(NULLIF(control_own_id(c.external_refs), '') || ' — ', '') || c.title
		  FROM controls c
		 WHERE c.tenant_id = $1 AND c.superseded_by IS NULL
		   AND EXISTS (SELECT 1 FROM jsonb_array_elements(c.external_refs) ref
		                WHERE ref->>'kind' = 'tested_under' AND ref->>'system' = $2)
		 ORDER BY c.title`},
	{kind: "framework_scopes", query: `
		SELECT name FROM framework_scopes
		 WHERE tenant_id = $1 AND framework_version_id = ANY($2) ORDER BY name`},
	{kind: "audit_periods", query: `
		SELECT name FROM audit_periods
		 WHERE tenant_id = $1 AND framework_version_id = ANY($2) ORDER BY name`},
	{kind: "control_imports", query: `
		SELECT source_filename FROM control_import_batches
		 WHERE tenant_id = $1 AND (framework_version_id = ANY($2) OR scf_framework_version_id = ANY($2))
		 ORDER BY created_at`},
	{kind: "custom_mappings", undo: "retire the custom mappings", query: `
		SELECT r.code FROM fw_to_scf_overlay_edges e
		  JOIN framework_requirements r ON r.id = e.framework_requirement_id
		 WHERE e.tenant_id = $1 AND e.status = 'active' AND r.framework_version_id = ANY($2)
		 ORDER BY r.code`},
	{kind: "board_packs", query: `
		SELECT period_end::text FROM board_packs
		 WHERE tenant_id = $1
		   AND EXISTS (SELECT 1 FROM unnest($2::uuid[]) v WHERE position(v::text IN content::text) > 0)
		 ORDER BY period_end`},
	{kind: "board_briefs", query: `
		SELECT period_end::text FROM board_briefs
		 WHERE tenant_id = $1
		   AND EXISTS (SELECT 1 FROM unnest($2::uuid[]) v WHERE position(v::text IN content::text) > 0)
		 ORDER BY period_end`},
}

type ownVersion struct {
	ID           uuid.UUID
	Version      string
	Current      bool
	Requirements int
	CreatedAt    time.Time
}

type ownFramework struct {
	id         uuid.UUID
	name, slug string
	versions   []ownVersion // newest first
}

// readOwn reads one of the tenant's own frameworks; a bundled, another
// tenant's and an unknown id are all ErrNotFound. lock holds the framework
// and its versions until the transaction ends.
func readOwn(ctx context.Context, tx pgx.Tx, tenantID, frameworkID uuid.UUID, lock bool) (ownFramework, error) {
	f := ownFramework{id: frameworkID}
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	err := tx.QueryRow(ctx, `SELECT name, slug FROM frameworks WHERE tenant_id = $1 AND id = $2`+forUpdate,
		tenantID, frameworkID).Scan(&f.name, &f.slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, fmt.Errorf("frameworkimport: read framework: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT v.id, v.version, v.status = 'current',
		       (SELECT count(*) FROM framework_requirements r WHERE r.framework_version_id = v.id),
		       v.created_at
		  FROM framework_versions v
		 WHERE v.tenant_id = $1 AND v.framework_id = $2
		 ORDER BY v.id`+strings.Replace(forUpdate, "UPDATE", "UPDATE OF v", 1),
		tenantID, frameworkID)
	if err != nil {
		return f, fmt.Errorf("frameworkimport: read versions: %w", err)
	}
	if f.versions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ownVersion]); err != nil {
		return f, fmt.Errorf("frameworkimport: read versions: %w", err)
	}
	// Locked in id order, so two writers can't deadlock; listed newest first.
	slices.SortStableFunc(f.versions, func(a, b ownVersion) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return f, nil
}

// Own is one of the organisation's own frameworks, for a writer elsewhere
// that must run beside neither a rename nor a removal.
type Own struct {
	ID   uuid.UUID
	Slug string
	// Versions are newest first.
	Versions []OwnVersion
}

// OwnVersion is one version of an Own framework.
type OwnVersion struct {
	ID      uuid.UUID
	Version string
	Current bool
}

// OwnOfVersion reads the framework versionID belongs to; a bundled, another
// tenant's and an unknown version are all ErrNotFound. lock holds the
// framework and its versions as Rename and Remove do, in the same order.
func OwnOfVersion(ctx context.Context, tx pgx.Tx, tenantID, versionID uuid.UUID, lock bool) (Own, error) {
	frameworkID, err := frameworkOf(ctx, tx, tenantID, versionID)
	if err != nil {
		return Own{}, err
	}
	f, err := readOwn(ctx, tx, tenantID, frameworkID, lock)
	if err != nil {
		return Own{}, err
	}
	out := Own{ID: f.id, Slug: f.slug}
	for _, v := range f.versions {
		out.Versions = append(out.Versions, OwnVersion{ID: v.ID, Version: v.Version, Current: v.Current})
	}
	return out, nil
}

// removal describes removing versionID, or the whole framework when it is
// uuid.Nil or names the only version.
func removal(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, f ownFramework, versionID uuid.UUID) (Removal, error) {
	out := Removal{Framework: f.name, Confirm: f.name, WholeFramework: true, Versions: []string{}, Uses: []Use{}}
	target := f.versions
	current := true
	if versionID != uuid.Nil {
		i := 0
		for i < len(f.versions) && f.versions[i].ID != versionID {
			i++
		}
		if i == len(f.versions) {
			return out, ErrNotFound
		}
		if len(f.versions) > 1 {
			target = f.versions[i : i+1]
			current = f.versions[i].Current
			out.WholeFramework = false
			out.Confirm = f.versions[i].Version
			if current {
				for _, v := range f.versions {
					if v.ID != versionID {
						out.NewCurrent = v.Version
						break
					}
				}
			}
		}
	}
	ids := make([]uuid.UUID, 0, len(target))
	for _, v := range target {
		ids = append(ids, v.ID)
		out.Versions = append(out.Versions, v.Version)
		out.Requirements += v.Requirements
	}
	var retired, targets []uuid.UUID
	if err := tx.QueryRow(ctx, `
		SELECT ARRAY(SELECT e.id FROM fw_to_scf_overlay_edges e
		               JOIN framework_requirements r ON r.id = e.framework_requirement_id
		              WHERE e.tenant_id = $1 AND e.status <> 'active' AND r.framework_version_id = ANY($2)
		              ORDER BY e.id),
		       ARRAY(SELECT framework_version_id FROM framework_posture_targets
		              WHERE tenant_id = $1 AND framework_version_id = ANY($2)
		              ORDER BY framework_version_id)`,
		tenantID, ids).Scan(&retired, &targets); err != nil {
		return out, fmt.Errorf("frameworkimport: read what goes with it: %w", err)
	}
	out.RetiredMappings, out.Targets = len(retired), len(targets)
	listed, _ := json.Marshal([]any{ // strings, ids and a bool: cannot fail
		out.Framework, out.WholeFramework, ids, out.NewCurrent, retired, targets,
	})
	out.Digest = Digest(listed)

	for _, k := range useKinds {
		var arg any = ids
		if k.bySlug {
			if !current {
				continue
			}
			arg = f.slug
		}
		rows, err := tx.Query(ctx, k.query, tenantID, arg)
		if err != nil {
			return out, fmt.Errorf("frameworkimport: read %s: %w", k.kind, err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, fmt.Errorf("frameworkimport: read %s: %w", k.kind, err)
		}
		if len(names) == 0 {
			continue
		}
		out.Uses = append(out.Uses, Use{Kind: k.kind, Count: len(names), Names: names[:min(len(names), maxUseNames)]})
	}
	out.WayOut = wayOut(out.Uses, false)
	return out, nil
}

// wayOut says what the caller can do about uses, for a rename or a removal.
// It is "" when there are none.
func wayOut(uses []Use, renaming bool) string {
	if len(uses) == 0 {
		return ""
	}
	held := map[string]bool{}
	for _, u := range uses {
		held[u.Kind] = true
	}
	var todo []string
	for _, k := range useKinds {
		switch {
		case !held[k.kind]:
		case k.undo == "":
			return "You can upload it under the right name and use that from now on. " +
				"This one stays, because the audit periods, scopes, imports or reports that used it keep pointing at it and can't be moved."
		default:
			todo = append(todo, k.undo)
		}
	}
	verb := "remove"
	if renaming {
		verb = "rename"
	}
	out := "To " + verb + " it, " + strings.Join(todo, " and ") + ", then try again."
	if renaming && held["controls"] {
		out += " Or upload it under the right name, point the controls at that one, and remove this one."
	}
	return out
}

// Removal reports what removing would do. It writes nothing.
func (s *Store) Removal(ctx context.Context, frameworkID, versionID uuid.UUID) (Removal, error) {
	var out Removal
	err := s.inTx(ctx, func(tx pgx.Tx, tenantID uuid.UUID) error {
		if frameworkID == uuid.Nil {
			var err error
			if frameworkID, err = frameworkOf(ctx, tx, tenantID, versionID); err != nil {
				return err
			}
		}
		f, err := readOwn(ctx, tx, tenantID, frameworkID, false)
		if err != nil {
			return err
		}
		out, err = removal(ctx, tx, tenantID, f, versionID)
		return err
	})
	return out, err
}

func frameworkOf(ctx context.Context, tx pgx.Tx, tenantID, versionID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT framework_id FROM framework_versions WHERE tenant_id = $1 AND id = $2`,
		tenantID, versionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return id, ErrNotFound
	}
	if err != nil {
		return id, fmt.Errorf("frameworkimport: read version: %w", err)
	}
	return id, nil
}

// Rename gives one of the tenant's frameworks a new name and the slug that
// goes with it, while nothing uses it.
func (s *Store) Rename(ctx context.Context, frameworkID uuid.UUID, name, actor string) error {
	name = strings.TrimSpace(name)
	slug := Slugify(name)
	if slug == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameRunes ||
		!storable(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return ErrName
	}
	err := s.inTx(ctx, func(tx pgx.Tx, tenantID uuid.UUID) error {
		f, err := readOwn(ctx, tx, tenantID, frameworkID, true)
		if err != nil {
			return err
		}
		if name == f.name {
			return nil
		}
		uses, err := removal(ctx, tx, tenantID, f, uuid.Nil)
		if err != nil {
			return err
		}
		if len(uses.Uses) > 0 {
			uses.WayOut = wayOut(uses.Uses, true)
			return &InUseError{Removal: uses}
		}
		if err := refuseBundledName(ctx, tx, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE frameworks SET name = $3, slug = $4 WHERE tenant_id = $1 AND id = $2`,
			tenantID, f.id, name, slug); err != nil {
			return fmt.Errorf("frameworkimport: rename framework: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO framework_import_audit_log (
				tenant_id, framework_id, framework_name, previous_name, action, actor, requirement_count, rejected_count)
			VALUES ($1, $2, $3, $4, 'rename_framework', $5, 0, 0)`,
			tenantID, f.id, name, f.name, actor); err != nil {
			return fmt.Errorf("frameworkimport: write audit log: %w", err)
		}
		return nil
	})
	return changeError(err, ErrNameTaken)
}

// Remove deletes versionID, or the whole framework when it is uuid.Nil or
// names the only version, while nothing uses it. frameworkID may be uuid.Nil
// when versionID names it. confirm must restate Removal.Confirm, and digest
// the Removal the caller was shown.
func (s *Store) Remove(ctx context.Context, frameworkID, versionID uuid.UUID, confirm, digest, actor string) error {
	err := s.inTx(ctx, func(tx pgx.Tx, tenantID uuid.UUID) error {
		if frameworkID == uuid.Nil {
			var err error
			if frameworkID, err = frameworkOf(ctx, tx, tenantID, versionID); err != nil {
				return err
			}
		}
		f, err := readOwn(ctx, tx, tenantID, frameworkID, true)
		if err != nil {
			return err
		}
		what, err := removal(ctx, tx, tenantID, f, versionID)
		if err != nil {
			return err
		}
		if len(what.Uses) > 0 {
			return &InUseError{Removal: what}
		}
		if digest != what.Digest {
			return ErrChanged
		}
		if confirm != what.Confirm {
			return ErrConfirm
		}
		action := "remove_framework"
		var auditVersionID *uuid.UUID
		// The versions that went.
		auditVersion := strings.Join(what.Versions, ", ")
		if what.WholeFramework {
			if _, err := tx.Exec(ctx, `DELETE FROM frameworks WHERE tenant_id = $1 AND id = $2`,
				tenantID, f.id); err != nil {
				return fmt.Errorf("frameworkimport: remove framework: %w", err)
			}
		} else {
			action, auditVersionID = "remove_version", &versionID
			if err := removeVersion(ctx, tx, tenantID, f, versionID, what.NewCurrent); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO framework_import_audit_log (
				tenant_id, framework_id, framework_version_id, framework_name, version,
				action, actor, requirement_count, rejected_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 0)`,
			tenantID, f.id, auditVersionID, f.name, auditVersion, action, actor, what.Requirements); err != nil {
			return fmt.Errorf("frameworkimport: write audit log: %w", err)
		}
		return nil
	})
	return changeError(err, ErrBusy)
}

func removeVersion(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, f ownFramework, versionID uuid.UUID, newCurrent string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM framework_versions WHERE tenant_id = $1 AND id = $2`,
		tenantID, versionID); err != nil {
		return fmt.Errorf("frameworkimport: remove version: %w", err)
	}
	if newCurrent == "" {
		return nil
	}
	var nextID uuid.UUID
	if err := tx.QueryRow(ctx, `
		UPDATE framework_versions SET status = 'current'
		 WHERE tenant_id = $1 AND framework_id = $2 AND version = $3
		RETURNING id`, tenantID, f.id, newCurrent).Scan(&nextID); err != nil {
		return fmt.Errorf("frameworkimport: make the remaining version current: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE frameworks SET latest_version_id = $3 WHERE tenant_id = $1 AND id = $2`,
		tenantID, f.id, nextID); err != nil {
		return fmt.Errorf("frameworkimport: point at the remaining version: %w", err)
	}
	return nil
}

// changeError names the refusals the database itself makes when a use
// appears beside a change.
func changeError(err, onUnique error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "23505":
		return onUnique
	case "23503", "23001", "40001", "40P01":
		return ErrBusy
	}
	return err
}
