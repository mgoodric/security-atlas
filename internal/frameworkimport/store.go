package frameworkimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/tenancy"
)

const (
	// slugPrefix keeps an organisation's framework out of the catalog's slug
	// space, so it can't shadow a bundled framework, including one a later
	// release ships.
	slugPrefix = "org-"
	// privateIssuer fills frameworks.issuer, which is NOT NULL.
	privateIssuer = "Your organisation"

	maxNameRunes    = 200
	maxVersionRunes = 64
)

var (
	ErrName          = fmt.Errorf("a name of 1 to %d characters with at least one letter or digit is required", maxNameRunes)
	ErrVersion       = fmt.Errorf("a version of 1 to %d characters without %q or control characters is required", maxVersionRunes, ":")
	ErrBundledName   = errors.New("a bundled framework already has this name; choose another")
	ErrVersionExists = errors.New("this framework already has that version; a version is never edited, upload the correction as a new one")
	ErrNothingToAdd  = errors.New("no row was accepted, so there is nothing to add")
	ErrStalePreview  = errors.New("this framework changed since the preview; preview again before confirming")
)

// Target says where an upload would land.
type Target struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Slug    string `json:"slug"`
	// Exists is true when the organisation already has this framework; the
	// upload then becomes its current version.
	Exists         bool   `json:"exists"`
	CurrentVersion string `json:"current_version,omitempty"`

	frameworkID, currentVersionID uuid.UUID
}

// Basis identifies what an upload would land on: the framework and its
// current version, by id. A preview is stale once it changes.
func (t Target) Basis() string { return t.frameworkID.String() + "/" + t.currentVersionID.String() }

// Added is the version a confirmed upload created.
type Added struct {
	FrameworkID        string `json:"framework_id"`
	FrameworkVersionID string `json:"framework_version_id"`
	Slug               string `json:"slug"`
	Version            string `json:"version"`
	Requirements       int    `json:"requirements"`
	Rejected           int    `json:"rejected"`
}

// Upload identifies the file behind a confirmed import, for the audit log.
type Upload struct {
	Actor    string
	FileName string
	SHA256   string
	// Basis is the previewed Target.Basis().
	Basis string
}

// Digest is the hex sha256 the preview reports and the confirm restates.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Slugify reduces a framework name to its private slug, or "" when the name
// has no letter or digit.
func Slugify(name string) string {
	parts := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(parts) == 0 {
		return ""
	}
	return slugPrefix + strings.Join(parts, "-")
}

// foldName reduces a name or slug to what a reader would call the same:
// lower-case letters and digits only.
func foldName(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// clashes reports whether name reads as a bundled framework's name or slug. A
// bundled name's parenthetical expansion does not count: "SOC 2" clashes with
// "SOC 2 (System and Organization Controls 2)".
func clashes(name, bundledSlug, bundledName string) bool {
	got := foldName(name)
	short, _, _ := strings.Cut(bundledName, "(")
	for _, b := range []string{bundledSlug, bundledName, short} {
		if f := foldName(b); f != "" && f == got {
			return true
		}
	}
	return false
}

// Store writes tenant-private frameworks as the application role, under RLS.
type Store struct{ pool *pgxpool.Pool }

// NewStore wires a Store to the application pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Target checks the name and version and reports where an upload would land.
// It writes nothing.
func (s *Store) Target(ctx context.Context, name, version string) (Target, error) {
	var t Target
	err := s.inTx(ctx, func(tx pgx.Tx, tenantID uuid.UUID) error {
		var err error
		t, err = resolveTarget(ctx, tx, tenantID, name, version, false)
		return err
	})
	return t, err
}

// refuseBundledName refuses a new framework that reads as a bundled one. An
// organisation's existing framework is not re-checked: a later release that
// bundles its name must not stop its corrections.
func refuseBundledName(ctx context.Context, tx pgx.Tx, name string) error {
	rows, err := tx.Query(ctx, `SELECT slug, name FROM frameworks WHERE tenant_id IS NULL`)
	if err != nil {
		return fmt.Errorf("frameworkimport: list bundled frameworks: %w", err)
	}
	bundled, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Slug, Name string }])
	if err != nil {
		return fmt.Errorf("frameworkimport: list bundled frameworks: %w", err)
	}
	for _, b := range bundled {
		if clashes(name, b.Slug, b.Name) {
			return ErrBundledName
		}
	}

	return nil
}

// resolveTarget validates name and version against the catalog and the
// tenant's frameworks. lock takes the existing framework row FOR UPDATE so two
// uploads of new versions run one after the other.
func resolveTarget(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, name, version string, lock bool) (Target, error) {
	t := Target{Name: strings.TrimSpace(name), Version: strings.TrimSpace(version)}
	t.Slug = Slugify(t.Name)
	if t.Slug == "" || !utf8.ValidString(t.Name) || utf8.RuneCountInString(t.Name) > maxNameRunes || !storable(t.Name) {
		return t, ErrName
	}
	if t.Version == "" || !storable(t.Version) || strings.Contains(t.Version, ":") ||
		strings.ContainsFunc(t.Version, unicode.IsControl) ||
		utf8.RuneCountInString(t.Version) > maxVersionRunes {
		return t, ErrVersion
	}

	q := `SELECT id, name FROM frameworks WHERE tenant_id = $1 AND slug = $2`
	if lock {
		q += ` FOR UPDATE`
	}
	err := tx.QueryRow(ctx, q, tenantID, t.Slug).Scan(&t.frameworkID, &t.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, refuseBundledName(ctx, tx, t.Name)
	}
	if err != nil {
		return t, fmt.Errorf("frameworkimport: read framework: %w", err)
	}
	t.Exists = true
	var taken bool
	var currentID *uuid.UUID
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(bool_or(version = $3), false),
		       coalesce(max(version) FILTER (WHERE status = 'current'), ''),
		       (array_agg(id) FILTER (WHERE status = 'current'))[1]
		  FROM framework_versions
		 WHERE tenant_id = $1 AND framework_id = $2`,
		tenantID, t.frameworkID, t.Version).Scan(&taken, &t.CurrentVersion, &currentID); err != nil {
		return t, fmt.Errorf("frameworkimport: read versions: %w", err)
	}
	if currentID != nil {
		t.currentVersionID = *currentID
	}
	if taken {
		return t, ErrVersionExists
	}
	return t, nil
}

// Add writes the accepted rows as a new current version of the organisation's
// framework, creating the framework when it is new, and records it in the
// audit log. It is one transaction: nothing is left behind on failure. A
// version's requirements are inserted here and never again (ADR 0019).
func (s *Store) Add(ctx context.Context, name, version string, parsed *Parsed, up Upload) (Added, error) {
	if parsed.Accepted == 0 {
		return Added{}, ErrNothingToAdd
	}
	var out Added
	err := s.inTx(ctx, func(tx pgx.Tx, tenantID uuid.UUID) error {
		t, err := resolveTarget(ctx, tx, tenantID, name, version, true)
		if err != nil {
			return err
		}
		if up.Basis != "" && up.Basis != t.Basis() {
			return ErrStalePreview
		}
		action := "add_version"
		if !t.Exists {
			action = "add_framework"
			t.frameworkID = uuid.New()
			if _, err := tx.Exec(ctx,
				`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, $3, $4, $5)`,
				t.frameworkID, tenantID, t.Name, t.Slug, privateIssuer); err != nil {
				return fmt.Errorf("frameworkimport: add framework: %w", err)
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE framework_versions SET status = 'legacy'
			  WHERE tenant_id = $1 AND framework_id = $2 AND status = 'current'`,
			tenantID, t.frameworkID); err != nil {
			return fmt.Errorf("frameworkimport: supersede current version: %w", err)
		}
		versionID := uuid.New()
		if _, err := tx.Exec(ctx,
			`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status, requirement_count)
			 VALUES ($1, $2, $3, $4, 'current', $5)`,
			versionID, tenantID, t.frameworkID, t.Version, parsed.Accepted); err != nil {
			return fmt.Errorf("frameworkimport: add version: %w", err)
		}
		rows := make([][]any, 0, parsed.Accepted)
		for _, r := range parsed.Rows {
			if r.Status == StatusAccepted {
				rows = append(rows, []any{uuid.New(), tenantID, versionID, r.Code, r.Title, r.Description})
			}
		}
		if err := insertRequirements(ctx, tx, rows); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE frameworks SET latest_version_id = $3 WHERE tenant_id = $1 AND id = $2`,
			tenantID, t.frameworkID, versionID); err != nil {
			return fmt.Errorf("frameworkimport: point at the new version: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO framework_import_audit_log (
				tenant_id, framework_id, framework_version_id, framework_name, version,
				action, actor, file_name, file_sha256, requirement_count, rejected_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			tenantID, t.frameworkID, versionID, t.Name, t.Version,
			action, up.Actor, up.FileName, up.SHA256, parsed.Accepted, parsed.Rejected); err != nil {
			return fmt.Errorf("frameworkimport: write audit log: %w", err)
		}
		out = Added{
			FrameworkID: t.frameworkID.String(), FrameworkVersionID: versionID.String(),
			Slug: t.Slug, Version: t.Version, Requirements: parsed.Accepted, Rejected: parsed.Rejected,
		}
		return nil
	})
	// Two first uploads of one name race past the read; the unique keys
	// refuse the loser.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Added{}, ErrVersionExists
	}
	return out, err
}

// insertRequirements writes one row per requirement in one batch. COPY is not
// available: it is refused on a table under row-level security.
func insertRequirements(ctx context.Context, tx pgx.Tx, rows [][]any) error {
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title, body)
			VALUES ($1, $2, $3, $4, $5, $6)`, r...)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("frameworkimport: add requirements: %w", err)
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx, uuid.UUID) error) error {
	raw, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return err
	}
	tenantID, err := uuid.Parse(raw)
	if err != nil {
		return fmt.Errorf("frameworkimport: tenant id: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("frameworkimport: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx, tenantID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("frameworkimport: commit: %w", err)
	}
	return nil
}
