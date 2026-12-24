package schemaregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Service is the DB-backed registry. It pairs an InMemory cache (hot path
// for IsRegistered) with sqlc queries for persistence and a JSON Schema
// validator for payload checking. Slice 014 introduces the type;
// future slices (013, 015+) call it the same way.
type Service struct {
	pool  *pgxpool.Pool
	cache *InMemory

	mu        sync.RWMutex
	compiled  map[string]*jsonschema.Schema    // kind|semver -> compiled validator (global rows)
	byKey     map[string]storedSchema          // kind|semver -> last-known stored schema (global rows)
	tenantSch map[string]map[string]*tenantRow // tenantID -> kind|semver -> compiled+stored
	// Slice 015: per-(kind|semver) redaction rules extracted from each
	// schema's x-redaction-rules extension key at load time. Empty when
	// the schema declares no rules. Read on the push hot path so we
	// avoid re-parsing the schema body per record.
	redaction map[string][]string
}

type storedSchema struct {
	id                pgtype.UUID
	kind              string
	semver            string
	schemaJSON        []byte
	owner             string
	defaultSCFAnchors []string
}

type tenantRow struct {
	compiled *jsonschema.Schema
	stored   storedSchema
}

// NewService constructs a DB-backed Service. The pool is the app-role
// pool — RLS is enforced for tenant-scoped writes through the
// `app.current_tenant` GUC, which the caller (HTTP/gRPC layer) sets
// per request.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{
		pool:      pool,
		cache:     New(nil),
		compiled:  map[string]*jsonschema.Schema{},
		byKey:     map[string]storedSchema{},
		tenantSch: map[string]map[string]*tenantRow{},
		redaction: map[string][]string{},
	}
}

// IsRegistered reports whether (kind, semver) is in the global cache. The
// gRPC evidence service uses this on the hot path; cache is loaded at boot
// by ImportPlatformSchemas + LoadFromDB.
func (s *Service) IsRegistered(kind, version string) bool {
	return s.cache.IsRegistered(kind, version)
}

// ImportPlatformSchemas walks the embedded schemas FS, inserts every
// (kind, semver) that is not already present in the DB as a global row,
// and seeds the in-memory cache. Idempotent — re-running with the same
// FS is a no-op. Must run as a BYPASSRLS connection (atlas_migrate) because
// global rows have tenant_id NULL and atlas_app's RLS does not permit
// INSERT with tenant_id NULL.
//
// Returns the inserted count + the total count after import. The caller
// (cmd/atlas/main.go) logs both at boot.
func (s *Service) ImportPlatformSchemas(ctx context.Context, root fs.FS) (inserted, total int, err error) {
	schemas, err := LoadPlatformSchemas(root)
	if err != nil {
		return 0, 0, fmt.Errorf("load platform schemas: %w", err)
	}
	q := dbx.New(s.pool)
	for _, ps := range schemas {
		sem, err := ParseSemver(ps.Semver)
		if err != nil {
			return inserted, 0, fmt.Errorf("schema %s/%s: %w", ps.Kind, ps.Semver, err)
		}
		// Skip if already present.
		_, err = q.GetEvidenceKindSchemaGlobal(ctx, dbx.GetEvidenceKindSchemaGlobalParams{
			Kind:   ps.Kind,
			Semver: ps.Semver,
		})
		if err == nil {
			continue
		}
		// Compile up-front so a malformed bundled schema is caught at boot.
		if _, err := compileSchema(ps.SchemaJSON); err != nil {
			return inserted, 0, fmt.Errorf("compile %s/%s: %w", ps.Kind, ps.Semver, err)
		}
		anchors := ps.DefaultSCFAnchors
		if anchors == nil {
			anchors = []string{}
		}
		_, err = q.InsertEvidenceKindSchema(ctx, dbx.InsertEvidenceKindSchemaParams{
			ID:                pgtype.UUID{Bytes: uuid.New(), Valid: true},
			TenantID:          pgtype.UUID{Valid: false},
			Kind:              ps.Kind,
			Semver:            ps.Semver,
			Major:             int32(sem.Major),
			Minor:             int32(sem.Minor),
			Patch:             int32(sem.Patch),
			SchemaJson:        ps.SchemaJSON,
			Owner:             ps.Owner,
			DefaultScfAnchors: anchors,
			CreatedBy:         "platform-bundled",
		})
		if err != nil {
			// Another replica booting at the same time inserted it between
			// the read above and this insert. Carry on with the rest.
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
				continue
			}
			return inserted, 0, fmt.Errorf("insert %s/%s: %w", ps.Kind, ps.Semver, err)
		}
		inserted++
	}
	// Refresh cache from DB so subsequent IsRegistered/Validate calls see
	// every global row (including ones we just inserted).
	if err := s.LoadFromDB(ctx); err != nil {
		return inserted, 0, err
	}
	s.mu.RLock()
	total = len(s.byKey)
	s.mu.RUnlock()
	return inserted, total, nil
}

// LoadFromDB hydrates the in-memory cache + compiled-schema map from the
// `evidence_kind_schemas` table. Reads global rows only — tenant rows are
// loaded on demand inside the request path via getTenantRow.
func (s *Service) LoadFromDB(ctx context.Context) error {
	q := dbx.New(s.pool)
	rows, err := q.ListEvidenceKindSchemasGlobal(ctx, dbx.ListEvidenceKindSchemasGlobalParams{
		Limit:  10000,
		Offset: 0,
	})
	if err != nil {
		return fmt.Errorf("list global schemas: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compiled = map[string]*jsonschema.Schema{}
	s.byKey = map[string]storedSchema{}
	s.redaction = map[string][]string{}
	s.cache = New(nil)
	for _, r := range rows {
		if err := s.addGlobalLocked(storedSchema{
			id:                r.ID,
			kind:              r.Kind,
			semver:            r.Semver,
			schemaJSON:        r.SchemaJson,
			owner:             r.Owner,
			defaultSCFAnchors: r.DefaultScfAnchors,
		}); err != nil {
			return err
		}
	}
	return nil
}

// addGlobalLocked compiles one global schema row into the caches. The
// caller holds s.mu for writing.
func (s *Service) addGlobalLocked(row storedSchema) error {
	compiled, err := compileSchema(row.schemaJSON)
	if err != nil {
		return fmt.Errorf("compile %s/%s: %w", row.kind, row.semver, err)
	}
	key := cacheKey(row.kind, row.semver)
	s.compiled[key] = compiled
	s.byKey[key] = row
	// Slice 015: extract x-redaction-rules. A malformed list is
	// fatal at load — we'd rather refuse to start than silently
	// fail-open on secret redaction.
	rules, rerr := redact.ExtractRulesFromSchema(row.schemaJSON)
	if rerr != nil {
		return fmt.Errorf("redaction rules %s/%s: %w", row.kind, row.semver, rerr)
	}
	if len(rules) > 0 {
		s.redaction[key] = rules
	}
	s.cache.Register(row.kind, row.semver)
	return nil
}

// NewEmbedded returns a Service with no database, holding only the
// bundled platform schemas from root (normally PlatformSchemasFS()). Its
// ValidatePayload is the code the push path runs, so a connector's tests
// can check its payloads against the registered schema without Postgres
// (#2815). Tenant-private kinds and every write method need the pool and
// are unavailable: a lookup that would reach the database reports
// ErrUnknownKind.
func NewEmbedded(root fs.FS) (*Service, error) {
	schemas, err := LoadPlatformSchemas(root)
	if err != nil {
		return nil, fmt.Errorf("load platform schemas: %w", err)
	}
	s := NewService(nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ps := range schemas {
		if err := s.addGlobalLocked(storedSchema{
			kind:              ps.Kind,
			semver:            ps.Semver,
			schemaJSON:        ps.SchemaJSON,
			owner:             ps.Owner,
			defaultSCFAnchors: ps.DefaultSCFAnchors,
		}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// IsRegisteredForTenant implements ingest.TenantAwareRegistry (slice 015).
// Returns true if (kind, semver) is registered globally OR as a private
// kind under tenantID.
//
// AC-6 / TestAC6_RedactionAtIngestion depends on this: the test
// registers `secret.scan.v1` as a tenant-private kind, so a
// global-only IsRegistered probe would reject the push as unknown
// and the consumer would Term it as poison.
func (s *Service) IsRegisteredForTenant(ctx context.Context, tenantID, kind, version string) bool {
	ok, err := s.LookupRegistered(ctx, tenantID, kind, version)
	return err == nil && ok
}

// LookupRegistered is IsRegisteredForTenant that tells a failed read apart
// from an unregistered kind, so ingest can ask for a retry instead of
// refusing the record for good.
func (s *Service) LookupRegistered(ctx context.Context, tenantID, kind, version string) (bool, error) {
	if s.cache.IsRegistered(kind, version) {
		return true, nil
	}
	if tenantID == "" {
		return false, nil
	}
	// lookupCompiled reads the database once per (tenant, kind, semver)
	// and memoizes.
	_, err := s.lookupCompiled(ctx, tenantID, kind, version)
	if errors.Is(err, ErrUnknownKind) {
		return false, nil
	}
	return err == nil, err
}

// RedactionRulesFor implements redact.Lookup (slice 015). It returns the
// union of the bundled (global) schema's rules for (kind, semver) and the
// rules of the tenant's own registration of the same (kind, semver), which
// a later release may also bundle. A rule only ever replaces a whole value
// with redact.Marker, so the union is the stricter of the two: a rule on a
// parent path covers one on its child, whichever side declares it.
//
// The tenant's rows are read from the database on every call and never
// cached: a registration made on another replica applies at once, and a
// stale answer would write plaintext to an append-only ledger. Inside a
// caller's transaction (redact.WithTx) the read runs on it.
//
// Empty slice + nil error means "no rules". A read that fails, or a kind
// that is not found, is an error: the caller must not fall back to part of
// the rules.
func (s *Service) RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error) {
	s.mu.RLock()
	key := cacheKey(kind, version)
	_, known := s.compiled[key]
	rules := append([]string(nil), s.redaction[key]...)
	s.mu.RUnlock()

	// A NewEmbedded Service has no pool and holds bundled schemas only.
	var rows []RegisteredSchema
	if tenantID != "" && s.pool != nil {
		var err error
		if rows, err = s.redactionRows(ctx, tenantID, kind, version); err != nil {
			return nil, err
		}
	}
	if !known && len(rows) == 0 {
		return nil, ErrUnknownKind
	}
	for _, row := range rows {
		more, err := redact.ExtractRulesFromSchema(row.SchemaJSON)
		if err != nil {
			return nil, fmt.Errorf("%w: redaction rules %s/%s: %w", ErrSchemaUnusable, kind, version, err)
		}
		for _, r := range more {
			if !slices.Contains(rules, r) {
				rules = append(rules, r)
			}
		}
	}
	return rules, nil
}

// redactionRows reads the tenant's row and the global row for (kind,
// semver), whichever exist. The global one is read too because a replica's
// cache can predate the release that bundled it.
func (s *Service) redactionRows(ctx context.Context, tenantID, kind, version string) ([]RegisteredSchema, error) {
	tenantUUID, err := uuid.Parse(tenantID)
	if err != nil {
		return nil, fmt.Errorf("tenant_id must be a UUID: %w", err)
	}
	var out []RegisteredSchema
	read := func(tx pgx.Tx) error {
		q := dbx.New(tx)
		// Prefers the tenant's row, else returns the global one.
		row, gerr := q.GetEvidenceKindSchemaForTenant(ctx, dbx.GetEvidenceKindSchemaForTenantParams{
			TenantID: pgtype.UUID{Bytes: tenantUUID, Valid: true},
			Kind:     kind, Semver: version,
		})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return nil
		}
		if gerr != nil {
			return gerr
		}
		out = append(out, toRegistered(row))
		if !row.TenantID.Valid {
			return nil
		}
		global, gerr := q.GetEvidenceKindSchemaGlobal(ctx, dbx.GetEvidenceKindSchemaGlobalParams{
			Kind: kind, Semver: version,
		})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return nil
		}
		if gerr != nil {
			return gerr
		}
		out = append(out, toRegistered(global))
		return nil
	}
	if err = s.readAsTenant(ctx, tenantID, read); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRegistryReadFailed, err)
	}
	return out, nil
}

// readAsTenant runs read with the tenant GUC set, on the caller's
// transaction when ctx carries one (redact.WithTx), so a caller holding a
// pooled connection does not need a second. Without the GUC, RLS hides the
// tenant's rows.
func (s *Service) readAsTenant(ctx context.Context, tenantID string, read func(pgx.Tx) error) error {
	apply := func(tx pgx.Tx) error {
		tctx, err := tenancy.WithTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if err := tenancy.ApplyTenant(tctx, tx); err != nil {
			return err
		}
		return read(tx)
	}
	if tx, ok := redact.TxFrom(ctx); ok {
		return apply(tx)
	}
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, apply)
}

// ValidatePayload checks `payload` (the raw JSON bytes of an evidence
// record's payload field) against the JSON Schema for (kind, semver).
// Slice 013 calls this on the push hot path. A bundled schema wins over a
// tenant's own of the same (kind, semver): the platform's writers build
// payloads for the bundled one. Returns nil on conform;
// ErrUnknownKind if the (kind, semver) is not registered; or a wrapped
// validation error.
func (s *Service) ValidatePayload(ctx context.Context, tenantID, kind, version string, payload []byte) error {
	compiled, err := s.lookupCompiled(ctx, tenantID, kind, version)
	if err != nil {
		return err
	}

	var v any
	if err := json.Unmarshal(payload, &v); err != nil {
		return errors.New("decode payload: not valid JSON")
	}
	if err := compiled.Validate(v); err != nil {
		return fmt.Errorf("schema %s/%s rejected payload: %s", kind, version, violations(err))
	}
	return nil
}

// ErrUnknownKind is returned by ValidatePayload / Get when (kind, semver)
// is not registered.
var ErrUnknownKind = errors.New("schemaregistry: unknown (kind, semver)")

// ErrRegistryReadFailed is returned when the backing registry table could
// not be read. It is distinct from ErrUnknownKind so read-surface handlers
// can return a retryable dependency-failure status without leaking DB detail.
var ErrRegistryReadFailed = errors.New("schemaregistry: registry read failed")

// ErrSchemaUnusable means the stored schema for (kind, semver) was read but
// cannot be used: it no longer compiles, or its x-redaction-rules are
// malformed. Unlike ErrRegistryReadFailed, retrying does not help.
var ErrSchemaUnusable = errors.New("schemaregistry: stored schema cannot be used")

// ErrUnauthorized is returned by Register when the caller's credential is
// not flagged admin. Translates to HTTP 403 at the handler.
var ErrUnauthorized = errors.New("schemaregistry: admin credential required")

// ErrEmptyOwner is returned by Register when the request omits owner.
var ErrEmptyOwner = errors.New("schemaregistry: owner is required")

// ErrAnonymous is returned by Register when no credential is present in
// context. Translates to HTTP 401 at the handler.
var ErrAnonymous = errors.New("schemaregistry: registration requires an authenticated credential")

// RegisterRequest is the input to Service.Register.
type RegisterRequest struct {
	// TenantID is the tenant the private kind belongs to. Empty string is
	// rejected — admin-only registration of GLOBAL kinds is handled via
	// the bundled-schema importer, not the HTTP API. Anti-criterion: no
	// admin can silently inject into the global namespace at runtime.
	TenantID   string
	Kind       string
	Semver     string
	SchemaJSON []byte
	Owner      string
	// IsAdmin is true when the calling credential administers its tenant.
	// The handler (api/schemaregistry HTTP) sets it from
	// authz.IsTenantAdmin on the credential in context (#2674);
	// Service.Register treats !IsAdmin as ErrUnauthorized.
	IsAdmin       bool
	HasCredential bool
	CreatedBy     string
	// DefaultSCFAnchors is the optional list of SCF anchor IDs the
	// platform should default to when this evidence kind is referenced.
	DefaultSCFAnchors []string
}

// RegisteredSchema is what Register / Get return.
type RegisteredSchema struct {
	ID                string
	TenantID          string // empty when global
	Kind              string
	Semver            string
	SchemaJSON        json.RawMessage
	Owner             string
	DefaultSCFAnchors []string
	CreatedBy         string
}

// Register inserts a tenant-private (kind, semver). Enforces:
//
//   - HasCredential = false → ErrAnonymous (no anonymous registration)
//   - IsAdmin = false → ErrUnauthorized
//   - Owner empty → ErrEmptyOwner
//   - TenantID empty → ErrUnauthorized (global registration not via HTTP)
//   - Semver not parseable → semver error
//   - AC-5 semver rules → SemverConflict
//   - Schema fails to compile (malformed JSON Schema) → compile error
//   - Minor bump requires additive over the prior highest (kind, major.X)
//     → additive error
//   - DB UNIQUE violation on (tenant_id, kind, semver) → wrapped duplicate
func (s *Service) Register(ctx context.Context, req RegisterRequest) (RegisteredSchema, error) {
	if !req.HasCredential {
		return RegisteredSchema{}, ErrAnonymous
	}
	if !req.IsAdmin {
		return RegisteredSchema{}, ErrUnauthorized
	}
	if req.TenantID == "" {
		// Reject silently-globalizing private kinds — the global namespace is
		// owned by the bundled-schema importer, not the HTTP API.
		return RegisteredSchema{}, ErrUnauthorized
	}
	if req.Owner == "" {
		return RegisteredSchema{}, ErrEmptyOwner
	}
	if req.Kind == "" {
		return RegisteredSchema{}, fmt.Errorf("kind is required")
	}
	tenantUUID, err := uuid.Parse(req.TenantID)
	if err != nil {
		return RegisteredSchema{}, fmt.Errorf("tenant_id must be a UUID: %w", err)
	}
	proposed, err := ParseSemver(req.Semver)
	if err != nil {
		return RegisteredSchema{}, err
	}
	if _, err := compileSchema(req.SchemaJSON); err != nil {
		return RegisteredSchema{}, fmt.Errorf("schema is not valid JSON Schema 2020-12: %w", err)
	}
	// A rule the redactor cannot apply would refuse every push of this
	// version, and a registered version cannot be replaced.
	if _, err := redact.ExtractRulesFromSchema(req.SchemaJSON); err != nil {
		return RegisteredSchema{}, err
	}

	// All RLS-bound work runs inside a transaction with the tenant GUC
	// set. The SELECTs for the version list need it for tenant rows to
	// be visible; the INSERT needs it for the WITH CHECK policy to pass.
	var out RegisteredSchema
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		tenantCtx, terr := tenancy.WithTenant(ctx, req.TenantID)
		if terr != nil {
			return terr
		}
		if terr := tenancy.ApplyTenant(tenantCtx, tx); terr != nil {
			return terr
		}
		q := dbx.New(tx)

		// AC-5: gather all existing versions visible to the tenant for
		// this kind (global rows are always visible; tenant rows visible
		// only via the GUC just applied).
		existing, lerr := q.ListEvidenceKindSchemaVersionsForKind(ctx, dbx.ListEvidenceKindSchemaVersionsForKindParams{
			TenantID: pgtype.UUID{Bytes: tenantUUID, Valid: true},
			Kind:     req.Kind,
		})
		if lerr != nil {
			return fmt.Errorf("list existing versions: %w", lerr)
		}
		existingSemvers := make([]Semver, 0, len(existing))
		for _, r := range existing {
			sv, perr := ParseSemver(r.Semver)
			if perr != nil {
				continue
			}
			existingSemvers = append(existingSemvers, sv)
		}
		if serr := EnforceSemver(req.Kind, proposed, existingSemvers); serr != nil {
			return serr
		}

		// Additive check for minor bumps over the prior highest on the
		// same major.
		if hasSameMajor(existingSemvers, proposed.Major) && proposed.Minor > 0 && proposed.Patch == 0 {
			prior := highestOnMajor(existing, proposed.Major)
			if prior != nil && proposed.Major == int(prior.Major) && proposed.Minor == int(prior.Minor)+1 {
				if aerr := CheckAdditiveOver(prior.SchemaJson, req.SchemaJSON); aerr != nil {
					return aerr
				}
			}
		}

		anchors := req.DefaultSCFAnchors
		if anchors == nil {
			anchors = []string{}
		}
		row, ierr := q.InsertEvidenceKindSchema(ctx, dbx.InsertEvidenceKindSchemaParams{
			ID:                pgtype.UUID{Bytes: uuid.New(), Valid: true},
			TenantID:          pgtype.UUID{Bytes: tenantUUID, Valid: true},
			Kind:              req.Kind,
			Semver:            req.Semver,
			Major:             int32(proposed.Major),
			Minor:             int32(proposed.Minor),
			Patch:             int32(proposed.Patch),
			SchemaJson:        req.SchemaJSON,
			Owner:             req.Owner,
			DefaultScfAnchors: anchors,
			CreatedBy:         req.CreatedBy,
		})
		if ierr != nil {
			return fmt.Errorf("insert: %w", ierr)
		}
		out = RegisteredSchema{
			ID:                uuid.UUID(row.ID.Bytes).String(),
			TenantID:          req.TenantID,
			Kind:              row.Kind,
			Semver:            row.Semver,
			SchemaJSON:        row.SchemaJson,
			Owner:             row.Owner,
			DefaultSCFAnchors: row.DefaultScfAnchors,
			CreatedBy:         row.CreatedBy,
		}
		return nil
	})
	if err != nil {
		return RegisteredSchema{}, err
	}
	return out, nil
}

// List returns every (kind, semver) visible to tenantID — global rows plus
// the tenant's private rows. If tenantID is empty, only global rows are
// returned. Wrapped in a transaction with the tenant GUC set so RLS lets
// tenant rows through (global rows are always visible).
func (s *Service) List(ctx context.Context, tenantID string, limit, offset int32) ([]RegisteredSchema, error) {
	if tenantID == "" {
		rows, err := dbx.New(s.pool).ListEvidenceKindSchemasGlobal(ctx, dbx.ListEvidenceKindSchemasGlobalParams{
			Limit: limit, Offset: offset,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRegistryReadFailed, err)
		}
		return toRegisteredSlice(rows), nil
	}
	tenantUUID, err := uuid.Parse(tenantID)
	if err != nil {
		return nil, fmt.Errorf("tenant_id must be a UUID: %w", err)
	}
	var out []RegisteredSchema
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		tctx, terr := tenancy.WithTenant(ctx, tenantID)
		if terr != nil {
			return terr
		}
		if terr := tenancy.ApplyTenant(tctx, tx); terr != nil {
			return terr
		}
		rows, lerr := dbx.New(tx).ListEvidenceKindSchemasForTenant(ctx, dbx.ListEvidenceKindSchemasForTenantParams{
			TenantID: pgtype.UUID{Bytes: tenantUUID, Valid: true},
			Limit:    limit, Offset: offset,
		})
		if lerr != nil {
			return fmt.Errorf("%w: %w", ErrRegistryReadFailed, lerr)
		}
		out = toRegisteredSlice(rows)
		return nil
	})
	return out, err
}

// Get returns one (kind, semver) visible to tenantID. Tenant-private rows
// shadow global rows when both exist for the same (kind, semver). Wrapped
// in a tenant-GUC transaction so RLS lets the tenant row through.
func (s *Service) Get(ctx context.Context, tenantID, kind, version string) (RegisteredSchema, error) {
	if tenantID == "" {
		row, err := dbx.New(s.pool).GetEvidenceKindSchemaGlobal(ctx, dbx.GetEvidenceKindSchemaGlobalParams{
			Kind: kind, Semver: version,
		})
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return RegisteredSchema{}, fmt.Errorf("%w: %w", ErrRegistryReadFailed, err)
			}
			return RegisteredSchema{}, ErrUnknownKind
		}
		return toRegistered(row), nil
	}
	tenantUUID, err := uuid.Parse(tenantID)
	if err != nil {
		return RegisteredSchema{}, fmt.Errorf("tenant_id must be a UUID: %w", err)
	}
	var out RegisteredSchema
	var unknown bool
	err = s.readAsTenant(ctx, tenantID, func(tx pgx.Tx) error {
		row, gerr := dbx.New(tx).GetEvidenceKindSchemaForTenant(ctx, dbx.GetEvidenceKindSchemaForTenantParams{
			TenantID: pgtype.UUID{Bytes: tenantUUID, Valid: true},
			Kind:     kind, Semver: version,
		})
		if gerr != nil {
			if !errors.Is(gerr, pgx.ErrNoRows) {
				return fmt.Errorf("%w: %w", ErrRegistryReadFailed, gerr)
			}
			unknown = true
			return nil
		}
		out = toRegistered(row)
		return nil
	})
	if err != nil {
		return RegisteredSchema{}, err
	}
	if unknown {
		return RegisteredSchema{}, ErrUnknownKind
	}
	return out, nil
}

// lookupCompiled returns the compiled validator for (tenantID, kind,
// semver). Loads from DB on cache miss. A loaded global schema wins over a
// tenant's own.
func (s *Service) lookupCompiled(ctx context.Context, tenantID, kind, version string) (*jsonschema.Schema, error) {
	// Global first: a tenant validator cached before the global rows were
	// loaded must not outlive the load.
	s.mu.RLock()
	if c, ok := s.compiled[cacheKey(kind, version)]; ok {
		s.mu.RUnlock()
		return c, nil
	}
	if row, ok := s.tenantSch[tenantID][cacheKey(kind, version)]; ok {
		s.mu.RUnlock()
		return row.compiled, nil
	}
	s.mu.RUnlock()

	// Slow path: hit the DB. Lets a private kind registered via Register
	// resolve without a full LoadFromDB refresh. A NewEmbedded Service has
	// no pool and stops here.
	if tenantID != "" && s.pool != nil {
		row, err := s.Get(ctx, tenantID, kind, version)
		if err != nil && !errors.Is(err, ErrUnknownKind) {
			// Every other failure, a failed begin included, is a read
			// that can be retried.
			return nil, fmt.Errorf("%w: %w", ErrRegistryReadFailed, err)
		}
		if err == nil && row.TenantID == tenantID {
			compiled, err := compileSchema(row.SchemaJSON)
			if err != nil {
				return nil, fmt.Errorf("%w: compile tenant schema %s/%s: %w", ErrSchemaUnusable, kind, version, err)
			}
			s.mu.Lock()
			if s.tenantSch[tenantID] == nil {
				s.tenantSch[tenantID] = map[string]*tenantRow{}
			}
			s.tenantSch[tenantID][cacheKey(kind, version)] = &tenantRow{
				compiled: compiled,
				stored: storedSchema{
					kind:              row.Kind,
					semver:            row.Semver,
					schemaJSON:        row.SchemaJSON,
					owner:             row.Owner,
					defaultSCFAnchors: row.DefaultSCFAnchors,
				},
			}
			s.mu.Unlock()
			return compiled, nil
		}
	}
	return nil, ErrUnknownKind
}

// InvalidateTenant drops the cached compiled validators for a tenant so a
// subsequent Validate call rereads from the DB. Called by Register after
// a successful insert.
func (s *Service) InvalidateTenant(tenantID string) {
	s.mu.Lock()
	delete(s.tenantSch, tenantID)
	s.mu.Unlock()
}

// ---- helpers ----

// assertFormatKey opts one schema version into enforcing its `format`
// keywords (#2930). Without it, `format` is an annotation only, which is the
// JSON Schema 2020-12 default and what every version registered before the
// key existed was accepted under. Opting in is per version so an existing
// version's acceptance never changes.
const assertFormatKey = "x-assert-format"

func compileSchema(body []byte) (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if obj, ok := doc.(map[string]any); ok {
		if v, present := obj[assertFormatKey]; present {
			on, isBool := v.(bool)
			if !isBool {
				return nil, fmt.Errorf("%s must be a boolean, got %T", assertFormatKey, v)
			}
			if on {
				c.AssertFormat()
			}
		}
	}
	// Use a stable, file-like URL so $id references inside the schema
	// resolve consistently.
	url := "mem://schema"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

func cacheKey(kind, semver string) string { return kind + "|" + semver }

func toRegistered(row dbx.EvidenceKindSchema) RegisteredSchema {
	out := RegisteredSchema{
		ID:                uuid.UUID(row.ID.Bytes).String(),
		Kind:              row.Kind,
		Semver:            row.Semver,
		SchemaJSON:        row.SchemaJson,
		Owner:             row.Owner,
		DefaultSCFAnchors: row.DefaultScfAnchors,
		CreatedBy:         row.CreatedBy,
	}
	if row.TenantID.Valid {
		out.TenantID = uuid.UUID(row.TenantID.Bytes).String()
	}
	return out
}

func toRegisteredSlice(rows []dbx.EvidenceKindSchema) []RegisteredSchema {
	out := make([]RegisteredSchema, len(rows))
	for i, r := range rows {
		out[i] = toRegistered(r)
	}
	return out
}

func hasSameMajor(existing []Semver, major int) bool {
	for _, e := range existing {
		if e.Major == major {
			return true
		}
	}
	return false
}

func highestOnMajor(rows []dbx.EvidenceKindSchema, major int) *dbx.EvidenceKindSchema {
	var best *dbx.EvidenceKindSchema
	for i, r := range rows {
		if int(r.Major) != major {
			continue
		}
		if best == nil ||
			r.Minor > best.Minor ||
			(r.Minor == best.Minor && r.Patch > best.Patch) {
			best = &rows[i]
		}
	}
	return best
}

// Ensure Service satisfies both Registry and PayloadValidator at compile
// time. (PayloadValidator takes ctx + tenantID; the interface above takes
// only kind/version — we expose the simpler shape on a thin adapter so
// the existing evidence service does not have to change.)
var _ Registry = (*Service)(nil)
