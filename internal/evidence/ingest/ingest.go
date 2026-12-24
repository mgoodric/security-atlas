// Package ingest is the ingestion stage of the evidence pipeline. It
// canonicalizes, hashes, schema-validates, scope-tags, and writes
// EvidenceRecord values to the append-only ledger.
//
// Constitutional invariant #2 (canvas §4.3): ingestion and evaluation are
// separated stages with an append-only evidence ledger between them. The
// ingest stage NEVER reads from the evaluation stage and the evaluation
// stage NEVER writes through this package. Slice 015 will swap the
// invocation substrate underneath this package (in-process call → NATS
// JetStream publish) without changing the package boundary or the
// Service.Process signature; the integration test in slice 013 asserts
// that boundary up-front.
//
// The package is intentionally substrate-agnostic: it does not import the
// HTTP/gRPC layer, knows nothing about transports, and has one external
// dependency for validation (the schema registry) plus the database.
// That isolation is what makes the slice-015 substrate swap mechanical.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/canonjson"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
	"github.com/mgoodric/security-atlas/internal/evidence/routed"
	"github.com/mgoodric/security-atlas/internal/evidence/unbound"
	"github.com/mgoodric/security-atlas/internal/scope"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// pgErrUniqueViolation is the SQLSTATE for a UNIQUE constraint trip.
// The idempotency partial-unique index trips here on a same-key, same-
// transaction race; we collapse that to "the record was just inserted
// by another in-flight push and is now deduplicated".
const pgErrUniqueViolation = "23505"

// MaxObservedAtSkew bounds how far the caller's observed_at may stray
// from received_at. EVIDENCE_SDK §9 calls this out as the replay-protection
// mitigation. Symmetric: past and future skew both rejected, on every path
// except a historical import (ForHistoricalImport), which lifts the past
// limit only.
const MaxObservedAtSkew = 24 * time.Hour

// ImportPath is the ingestion_path of a historical-import record (#1742).
const ImportPath = "import"

// ImportBatch identifies one historical evidence import (#1742): every
// record it writes carries the batch in its provenance, and every accepted
// and rejected attempt writes an evidence_audit_log row tied to it.
type ImportBatch struct {
	ID uuid.UUID
	// Source is the operator's free-text origin of the batch, e.g.
	// "FY25 SOC 2 Type II report".
	Source string
	// Importer is the admin credential that ran the import.
	Importer string
}

// MaxPayloadBytes caps the inline payload size. EVIDENCE_SDK §4.6 and
// AC-6 redirect payloads above this to S3 (slice 036). Until slice 036
// lands, the ingestion layer rejects oversized inline payloads with an
// explicit error pointing the caller at payload_uri.
const MaxPayloadBytes = 1 << 20 // 1 MiB

// auditWriteTimeout bounds the independent, best-effort reject-audit
// transaction (slice 381 F-ING-2). Each reject path opens its own tx to
// satisfy the tenant GUC requirement; under a reject storm (a
// misconfigured connector replaying at >100 RPS) those connection
// acquires can pile up. A 3-second ceiling — matching the slice-188
// best-effort audit pattern (internal/api/oauth) — caps the per-reject
// connect-attempt so a saturated pool fails the audit write fast rather
// than blocking. The verdict is already reached before writeAudit runs,
// so a timed-out audit write is dropped silently (best-effort by design).
const auditWriteTimeout = 3 * time.Second

// SchemaValidator is the validation hook into slice 014. Service.Process
// calls ValidatePayload for every record before any DB write. The
// signature mirrors `schemaregistry.Service.ValidatePayload`.
type SchemaValidator interface {
	ValidatePayload(ctx context.Context, tenantID, kind, version string, payload []byte) error
	IsRegistered(kind, version string) bool
}

// TenantAwareRegistry is the optional slice-015 hook into the schema
// registry: report whether a (kind, semver) is registered for the
// given tenant (tenant-private kinds shadow global kinds). When the
// validator does not implement this interface, Service.Process falls
// back to the global-only IsRegistered check — that's the slice-013
// InMemory path and is correct for unit tests with no tenant kinds.
//
// Why this exists: slice 015 introduced tenant-private kinds for
// per-kind redaction tests (`secret.scan.v1` under tenant A). The
// global-only IsRegistered cache would reject such pushes as
// "unknown kind" before reaching the redaction step. With the
// tenant-aware probe, ingest correctly accepts tenant-private kinds.
type TenantAwareRegistry interface {
	IsRegisteredForTenant(ctx context.Context, tenantID, kind, version string) bool
}

// RedactionLookup is the optional slice-015 hook into the schema
// registry: given a (kind, semver), return the JSONPath rules declared
// under the schema's `x-redaction-rules` extension key. A validator
// that does not implement this interface is treated as "no rules"
// (the slice-014 InMemory registry, for example).
type RedactionLookup interface {
	RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error)
}

// Decision enumerates the outcome of Service.Process. Every value maps to
// a row in evidence_audit_log; every value also maps to a status code at
// the HTTP / gRPC handler layer.
type Decision int

const (
	DecisionUnknown Decision = iota
	DecisionAccepted
	DecisionDeduplicated
	DecisionRejectedValidation
	DecisionRejectedUnknownKind
	DecisionRejectedIdempotencyMismatch
	DecisionRejectedScopeViolation
	DecisionRejectedObservedAtSkew
	DecisionRejectedOversized
	DecisionRejectedUnauthenticated
	DecisionRejectedRateLimit
	DecisionRejectedInternalError
	// DecisionRejectedConcurrentFreeze is ErrConcurrentFreeze: an audit
	// period froze while the write's transaction was open, and nothing was
	// written (#3060). It is not a server fault; the caller retries.
	DecisionRejectedConcurrentFreeze
	// DecisionRejectedSchemaUnusable is ErrSchemaUnusable: the stored schema
	// of the record's kind and version is broken. Retrying does not help.
	DecisionRejectedSchemaUnusable
)

// Reason codes an accepted push's audit row carries when ingest rewrote,
// or could not rewrite, the requested control link (#1910). The requested
// id stays in the record's control_ref either way.
const (
	// ReasonRedirectedSupersededControlID: control_id named a superseded
	// control; the record links to the active row of that control's bundle.
	ReasonRedirectedSupersededControlID = "redirected_superseded_control_id"
	// ReasonSupersededControlIDNoActive: control_id named a superseded
	// control whose bundle has no active row; the record keeps the
	// requested id rather than being dropped.
	ReasonSupersededControlIDNoActive = "superseded_control_id_no_active_row"
)

// String returns the audit-log decision token for d. Must match the
// evidence_audit_log_decision_chk CHECK constraint.
func (d Decision) String() string {
	switch d {
	case DecisionAccepted:
		return "accepted"
	case DecisionDeduplicated:
		return "deduplicated"
	case DecisionRejectedValidation:
		return "rejected_validation"
	case DecisionRejectedUnknownKind:
		return "rejected_unknown_kind"
	case DecisionRejectedIdempotencyMismatch:
		return "rejected_idempotency_mismatch"
	case DecisionRejectedScopeViolation:
		return "rejected_scope_violation"
	case DecisionRejectedObservedAtSkew:
		return "rejected_observed_at_skew"
	case DecisionRejectedOversized:
		return "rejected_oversized"
	case DecisionRejectedUnauthenticated:
		return "rejected_unauthenticated"
	case DecisionRejectedRateLimit:
		return "rejected_rate_limit"
	case DecisionRejectedConcurrentFreeze:
		return "rejected_concurrent_freeze"
	case DecisionRejectedSchemaUnusable:
		return "rejected_schema_unusable"
	default:
		return "rejected_internal_error"
	}
}

// Error categories the handler layer routes on. Each ties to a Decision
// and an HTTP status / gRPC code at the boundary; see the HTTP handler
// for the mapping.
var (
	ErrMissingField = errors.New("ingest: required field missing")
	ErrUnknownKind  = errors.New("ingest: evidence_kind not registered")
	// ErrRegistryUnavailable means a schema or its redaction rules could
	// not be read. Nothing was stored; the push can be retried.
	ErrRegistryUnavailable = errors.New("ingest: schema registry unavailable, retry later")
	ErrValidation          = errors.New("ingest: payload failed schema validation")
	// ErrSchemaUnusable means the schema registered for the record's kind and
	// version does not compile or has malformed redaction rules. Nothing was
	// stored, and the same push fails until the registration is fixed.
	ErrSchemaUnusable      = errors.New("ingest: the schema registered for this kind and version cannot be used; retrying will not help")
	ErrIdempotencyMismatch = errors.New("ingest: idempotency_key reused with different content")
	ErrScopeViolation      = errors.New("ingest: credential not authorized for this push")
	ErrObservedAtSkew      = errors.New("ingest: observed_at outside permitted skew window")
	ErrOversized           = errors.New("ingest: payload exceeds inline size limit; use payload_uri")
	// ErrOwnedKind refuses an owner-only kind (OwnedKind) on a Service
	// not built for it with WithOwnedKind (#2873). It wraps
	// ErrScopeViolation, so both transports answer 403 / PermissionDenied.
	ErrOwnedKind = fmt.Errorf("%w: evidence kind is written only by its platform handler", ErrScopeViolation)
	// ErrUnavailable is returned by ProcessInTx on a nil *Service: the
	// domain store was built without an ingest service (#1830).
	ErrUnavailable = errors.New("ingest: no ingest service wired")
	// ErrConcurrentFreeze is an audit period in the tenant frozen after the
	// write's transaction began (#3038). The row would carry an ingested_at
	// (the transaction start) before that frozen_at, so it would join a
	// frozen population whose hash never covered it. Nothing was written.
	// Process retries in a new transaction; ProcessInTx returns it, and the
	// caller's whole transaction can be retried. A domain writer's handler
	// answers 409 concurrent_freeze (httpresp.WriteConcurrentFreeze, #3060).
	ErrConcurrentFreeze = errors.New("ingest: an audit period was frozen while this write's transaction was open; nothing was written, retry")
)

// MaxFreezeAttempts bounds the retries after ErrConcurrentFreeze, in Process
// and in the historical import (RetryConcurrentFreeze). Each retry follows a
// freeze that committed during the previous attempt, so a third in a row is
// not expected.
const MaxFreezeAttempts = 3

// RetryConcurrentFreeze runs attempt, numbered from 1, until it returns
// anything other than ErrConcurrentFreeze or MaxFreezeAttempts have run, and
// returns the last error. Each attempt must open its own transaction: a new
// transaction's start, and so its rows' ingested_at, is after the freeze
// that refused the previous one.
func RetryConcurrentFreeze(attempt func(n int) error) error {
	for n := 1; ; n++ {
		err := attempt(n)
		if !errors.Is(err, ErrConcurrentFreeze) || n == MaxFreezeAttempts {
			return err
		}
	}
}

// CheckNoFreezeSinceTxStart returns ErrConcurrentFreeze when a tenant audit
// period was frozen at or after q's transaction began (#3038). Call it after
// the tenant evidence-freeze lock is granted, as its own statement.
//
// It is sound only under READ COMMITTED: there the statement's snapshot is
// taken after the lock, so it sees every freeze that committed before the
// lock was granted. Under REPEATABLE READ or SERIALIZABLE the snapshot is
// the transaction's first statement's and can miss such a freeze, so any
// other level fails closed (#3060).
func CheckNoFreezeSinceTxStart(ctx context.Context, q *dbx.Queries, tenantID pgtype.UUID) error {
	row, err := q.CountPeriodsFrozenSinceTxStart(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("count periods frozen since start: %w", err)
	}
	if row.Isolation != "read committed" {
		return fmt.Errorf("%w: the concurrent-freeze check needs READ COMMITTED, transaction is %s", ErrIsolationLevel, row.Isolation)
	}
	if row.FrozenSince > 0 {
		return ErrConcurrentFreeze
	}
	return nil
}

// ErrIsolationLevel is a write attempted in a transaction above READ
// COMMITTED, where CheckNoFreezeSinceTxStart cannot see a concurrent freeze
// (#3060). It is a caller bug and answers 500.
var ErrIsolationLevel = errors.New("ingest: transaction isolation level not supported")

// DomainWriterPath is the ingestion_path a platform-internal domain writer
// (change register, incident register, personnel security, access review)
// records on its evidence: the evidence is produced by an operator action
// inside the platform rather than pushed by a connector.
const DomainWriterPath = "manual_upload"

// ForDomainWriter returns svc tagged with DomainWriterPath, or nil for a
// nil svc so the store fails closed with ErrUnavailable.
func ForDomainWriter(svc *Service) *Service {
	if svc == nil {
		return nil
	}
	return svc.WithPath(DomainWriterPath)
}

// OwnedKind reports whether kind may be written only by its platform
// handler, never by a generic push (#2873). The owner-only kinds are the
// unbound kinds (internal/evidence/unbound): an unbound record counts for
// every control that queries its kind, tenant-wide, so a push credential
// that could send one would forge that evidence for all of them. Today that
// is policy.acknowledgment.v1, written by internal/api/policyacks.
func OwnedKind(kind string) bool {
	return contains(unbound.Kinds(), kind)
}

// SystemCredential is the credential a domain writer ingests under: a
// fixed system id, the tenant, and the only evidence kinds it may write,
// so the credential kind-scope check bounds it like a connector key.
func SystemCredential(id, tenantID string, kinds ...string) credstore.Credential {
	return credstore.Credential{ID: id, TenantID: tenantID, Kinds: kinds, System: true}
}

// credentialType is the provenance credential_type for cred.
func credentialType(cred credstore.Credential) string {
	if cred.System {
		return "system"
	}
	return "api_key" // OIDC/mTLS land in v2
}

// PayloadStruct converts a JSON-encodable value (typically a
// map[string]any) into the protobuf Struct an EvidenceRecord carries, by
// way of its JSON encoding, so json.RawMessage and integer fields convert
// the same way they would on the REST push path.
func PayloadStruct(v any) (*structpb.Struct, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("ingest: payload marshal: %w", err)
	}
	out := &structpb.Struct{}
	if err := protojson.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("ingest: payload to struct: %w", err)
	}
	return out, nil
}

// Receipt is the outcome of a successful (accepted or deduplicated)
// push. The caller (HTTP/gRPC handler) returns it to the pusher; the
// hash is the canonjson sha256 of the record.
type Receipt struct {
	RecordID     string
	Hash         string
	IngestedAt   time.Time
	CredentialID string
	Deduplicated bool
	// LinkedControlID is the UUID of the control the stored record links
	// to, or "" when control_id stayed a free-form, unlinked reference
	// (#2165). Read from the stored row, so a deduplicated push reports the
	// original record's linkage.
	LinkedControlID string
}

// ReceiptStatus is the pusher-visible terminal status for a publish receipt.
// It is read from evidence_audit_log, not inferred from ledger presence.
type ReceiptStatus struct {
	RecordID       string
	CredentialID   string
	Decision       string
	ReasonCode     string
	IdempotencyKey *string
	EvidenceKind   *string
	ReceivedAt     time.Time
}

// Service holds the dependencies of the ingestion stage. The pool MUST
// be the application-role pool (atlas_app NOSUPERUSER NOBYPASSRLS) so
// RLS policies are enforced; the migration role can BYPASSRLS and would
// hide tenant-isolation bugs.
type Service struct {
	pool  *pgxpool.Pool
	valid SchemaValidator
	clock func() time.Time
	// path is the ingestion_path tag written on every record. Defaults
	// to "push" — connector / webhook callers can construct a Service
	// with a different path tag via WithPath.
	path string
	// ownedKind is the one owner-only kind (OwnedKind) this copy may
	// write; "" on every Service except the owning handler's (#2873).
	ownedKind string
	// proposalKey accepts ProposalKeyPrefix; see LedgerOptions.ProposalKey.
	proposalKey bool
	// importBatch is set only on the copy ForHistoricalImport returns. It
	// lifts the past observed_at skew limit and stamps the batch on the
	// record and its audit rows (#1742). No transport handler holds such a
	// copy: only the admin import endpoint builds one, per request.
	importBatch *ImportBatch
	// marshalLedger is the protojson-marshal seam for the bytes that
	// LAND in the ledger (and feed the canonjson hash). Slice 379
	// (F-ING-1 closure) split the protojson marshal sites into two
	// semantically-distinct buckets:
	//
	//   1. PRE-redact marshal — for size-check + schema-validation.
	//      Bytes are discarded after the checks. Stays a direct
	//      `protojson.Marshal(rec.GetPayload())` call below; the
	//      bytes never reach the ledger.
	//   2. POST-redact marshal — for hash + ledger payload column.
	//      This is the only marshal whose output is RETAINED. Routed
	//      through this seam so the AC-1 unit test + AC-8 benchmark
	//      can count "marshals whose bytes we keep" and assert == 1.
	//
	// Production code constructs Service with `protojson.Marshal`
	// here. Tests swap in a counting wrapper to assert AC-1. This is
	// the cleanest expression of slice 379's "one marshal of record"
	// semantics — see decisions log D1 for the contradiction
	// resolution between AC-3 (slice-doc typo) and P0-4 (canonical
	// slice 015 D2 order).
	marshalLedger func(proto.Message) ([]byte, error)
	// afterBegin and beforeCommit are test hooks around Process's write
	// transaction (#3038): afterBegin runs once the transaction is open and
	// before the freeze lock, beforeCommit once the row is written and the
	// lock is held. ProcessInTx runs afterBegin(1) in the caller's
	// transaction (#3060). Both are nil outside tests.
	afterBegin   func(attempt int)
	beforeCommit func(attempt int)
	// noAudit makes writeAudit a no-op; set only on Check's copy.
	noAudit bool
	// rulesRead holds the redaction rules already read; non-nil only on a
	// ReadingRulesOnce copy.
	rulesRead map[[3]string][]string
}

// New constructs a Service over the supplied pool and validator. Pass
// nil clock for time.Now.
func New(pool *pgxpool.Pool, validator SchemaValidator) *Service {
	if pool == nil {
		panic("ingest: pool is required")
	}
	if validator == nil {
		panic("ingest: validator is required")
	}
	return &Service{
		pool:          pool,
		valid:         validator,
		clock:         func() time.Time { return time.Now().UTC() },
		path:          "push",
		marshalLedger: protojson.Marshal,
	}
}

// LookupReceiptStatus returns the latest audit decision for recordID scoped to
// the caller's tenant and credential. pgx.ErrNoRows means either the consumer
// has not reached a terminal decision yet or the receipt belongs to a different
// tenant/credential; callers should not distinguish those cases at the wire.
func (s *Service) LookupReceiptStatus(ctx context.Context, cred credstore.Credential, recordID uuid.UUID) (ReceiptStatus, error) {
	if cred.TenantID == "" {
		return ReceiptStatus{}, fmt.Errorf("ingest: credential has no tenant")
	}
	tenantCtx, err := tenancy.WithTenant(ctx, cred.TenantID)
	if err != nil {
		return ReceiptStatus{}, fmt.Errorf("ingest: tenant context: %w", err)
	}
	tx, err := s.pool.Begin(tenantCtx)
	if err != nil {
		return ReceiptStatus{}, err
	}
	defer func() { _ = tx.Rollback(tenantCtx) }()
	if err := tenancy.ApplyTenant(tenantCtx, tx); err != nil {
		return ReceiptStatus{}, err
	}
	row, err := dbx.New(tx).GetEvidenceAuditEntryByReceipt(tenantCtx, dbx.GetEvidenceAuditEntryByReceiptParams{
		TenantID:     pgUUID(cred.TenantID),
		CredentialID: cred.ID,
		RecordID:     pgtype.UUID{Bytes: recordID, Valid: true},
	})
	if err != nil {
		return ReceiptStatus{}, err
	}
	return ReceiptStatus{
		RecordID:       uuid.UUID(row.RecordID.Bytes).String(),
		CredentialID:   row.CredentialID,
		Decision:       row.Decision,
		ReasonCode:     row.ReasonCode,
		IdempotencyKey: row.IdempotencyKey,
		EvidenceKind:   row.EvidenceKind,
		ReceivedAt:     row.ReceivedAt.Time,
	}, nil
}

// withLedgerMarshaler returns a copy of s using the supplied marshal
// function for the bytes-we-keep (post-redact / no-redaction-rules)
// path. Test-only seam — production code uses the package default
// (`protojson.Marshal`). Lower-cased so it stays unexported;
// tests in the same package poke this via a sibling test-helper file.
func (s *Service) withLedgerMarshaler(m func(proto.Message) ([]byte, error)) *Service {
	copy := *s
	if m != nil {
		copy.marshalLedger = m
	}
	return &copy
}

// WithClock returns a copy of s with the supplied clock. Tests pin a
// deterministic clock so observed_at-skew assertions don't depend on
// wall-clock drift.
func (s *Service) WithClock(clock func() time.Time) *Service {
	copy := *s
	if clock != nil {
		copy.clock = clock
	}
	return &copy
}

// WithPath returns a copy of s with the supplied ingestion_path tag. The
// canvas distinguishes push / pull / subscribe / webhook / manual_upload
// at the ledger row (canvas §4.7) so the audit trail can answer "where
// did this evidence come from?" precisely.
func (s *Service) WithPath(path string) *Service {
	copy := *s
	copy.path = path
	// A path tag is never an import (#1742): drop any batch, so the past
	// skew limit is lifted only on the copy ForHistoricalImport returns.
	copy.importBatch = nil
	return &copy
}

// ForHistoricalImport returns a copy of s for one historical evidence
// import batch (#1742): ingestion_path "import", the batch in each record's
// provenance and audit rows, and an observed_at that may lie any distance
// in the past. The future skew limit still applies. Only the admin import
// path calls it; connector, push, attest and upload paths never do, so they
// keep the symmetric MaxObservedAtSkew check.
func (s *Service) ForHistoricalImport(batch ImportBatch) *Service {
	copy := *s
	copy.path = ImportPath
	b := batch
	copy.importBatch = &b
	return &copy
}

// importBatchID is the batch id for audit rows, or NULL off the import path.
func (s *Service) importBatchID() pgtype.UUID {
	if s == nil || s.importBatch == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: s.importBatch.ID, Valid: true}
}

// observedAtSkewAllowed reports whether skew (observed_at minus received_at)
// is inside the window this Service accepts.
func (s *Service) observedAtSkewAllowed(skew time.Duration) bool {
	if skew > MaxObservedAtSkew {
		return false
	}
	return s.importBatch != nil || skew >= -MaxObservedAtSkew
}

// WithOwnedKind returns a copy of s that may write the owner-only kind
// (OwnedKind). Only that kind's platform handler builds one; every other
// Service refuses the kind with ErrOwnedKind (#2873). It panics on a kind
// that is not owner-only: granting an ordinary kind is a wiring mistake,
// and a typo would otherwise leave the owner unable to write its kind.
func (s *Service) WithOwnedKind(kind string) *Service {
	if !OwnedKind(kind) {
		panic(fmt.Sprintf("ingest: WithOwnedKind(%q): not an owner-only kind", kind))
	}
	copy := *s
	copy.ownedKind = kind
	return &copy
}

// RefuseOwnedKind refuses rec when its kind is owner-only and s was not
// built for it, writing the rejected_scope_violation audit row (credential,
// kind, idempotency key) the way Process does. It returns nil otherwise. A
// push transport that answers before Process runs (the JetStream publisher)
// calls it so the pusher is refused synchronously and the attempt is still
// audited (#2873).
func (s *Service) RefuseOwnedKind(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential) error {
	return s.refuseOwnedKind(ctx, rec, cred, pgtype.UUID{})
}

func (s *Service) refuseOwnedKind(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential, recordID pgtype.UUID) error {
	kind := rec.GetEvidenceKind()
	if !OwnedKind(kind) || (s != nil && kind == s.ownedKind) {
		return nil
	}
	// A nil Service still refuses; it has no pool to audit with.
	if s != nil {
		s.writeAudit(ctx, cred, rec.GetIdempotencyKey(), kind, DecisionRejectedScopeViolation,
			fmt.Sprintf("kind %s is written only by its platform handler", kind), recordID)
	}
	return fmt.Errorf("%w: %s", ErrOwnedKind, kind)
}

// ProposalKeyPrefix starts the idempotency_key of the record a confirmed
// MCP write proposal writes. No pushed record may use it.
const ProposalKeyPrefix = "mcp-proposal:"

// ErrReservedKey refuses a record whose idempotency_key starts with
// ProposalKeyPrefix. It wraps ErrValidation.
var ErrReservedKey = fmt.Errorf("%w: idempotency_key prefix %q is reserved", ErrValidation, ProposalKeyPrefix)

// RefuseReservedKey refuses, and audits, a pushed record that uses
// ProposalKeyPrefix. Process makes the same check; the publish path calls
// this so the pusher hears the refusal.
func (s *Service) RefuseReservedKey(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential) error {
	return s.refuseReservedKey(ctx, rec, cred, pgtype.UUID{})
}

func (s *Service) refuseReservedKey(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential, recordID pgtype.UUID) error {
	if !strings.HasPrefix(rec.GetIdempotencyKey(), ProposalKeyPrefix) || (s != nil && s.proposalKey) {
		return nil
	}
	// A nil Service still refuses; it has no pool to audit with.
	if s != nil {
		s.writeAudit(ctx, cred, rec.GetIdempotencyKey(), rec.GetEvidenceKind(), DecisionRejectedValidation,
			"idempotency_key uses a reserved prefix", recordID)
	}
	return ErrReservedKey
}

// Process runs the ingestion stage for one EvidenceRecord:
//
//  1. Validate every required proto field (AC-2)
//  2. Validate observed_at is within MaxObservedAtSkew of received_at (AC-8)
//  3. Reject oversized inline payloads (AC-6 partial — slice 036 pending)
//  4. Reject unknown evidence_kind via the schema registry hook (AC-9)
//  5. Schema-validate payload via the registry hook
//  6. Enforce credential.Kinds and credential.ScopePredicate
//  7. sha256 the canonicalized record
//  8. Look up by (tenant_id, idempotency_key) — return the original
//     receipt on dedup (AC-3), or reject 409 on hash mismatch (AC-4)
//  9. Append-only INSERT into evidence_records inside a tenant-GUC tx
//
// The decision is also written to evidence_audit_log on every code path
// — accepted, deduplicated, OR rejected — keyed by credential id (AC-7).
//
// Process is the boundary slice 015 will preserve. The function does NOT
// call into any transport layer or any evaluation code.
func (s *Service) Process(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential) (Receipt, Decision, error) {
	return s.ProcessWithRecordID(ctx, rec, cred, pgtype.UUID{})
}

// ProcessWithRecordID runs Process using recordID as the ledger/audit id when
// it is valid. The stream-buffer consumer uses this to make the publish-time
// receipt id the same id a pusher later polls for terminal status.
func (s *Service) ProcessWithRecordID(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential, recordID pgtype.UUID) (Receipt, Decision, error) {
	p, decision, err := s.prepare(ctx, rec, cred, recordID)
	if err != nil {
		return Receipt{}, decision, err
	}

	// The DB write runs inside a transaction with the tenant GUC set so
	// RLS allows the INSERT (tenant_insert WITH CHECK). The idempotency
	// dedup also happens inside that tx so a same-key concurrent push
	// either observes the existing row OR trips the UNIQUE index.
	tenantCtx, terr := tenancy.WithTenant(ctx, cred.TenantID)
	if terr != nil {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError, "WithTenant: "+terr.Error(), recordID)
		return Receipt{}, DecisionRejectedInternalError, fmt.Errorf("ingest: tenant context: %w", terr)
	}

	var newRecord dbx.EvidenceRecord
	var deduped bool
	var reason string
	// #3038: a freeze committed between an attempt's BEGIN and its lock, and
	// nothing was written. A new transaction's ingested_at is after that
	// freeze, so the row stays out of its population.
	err = RetryConcurrentFreeze(func(attempt int) error {
		return pgx.BeginTxFunc(tenantCtx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if terr := tenancy.ApplyTenant(tenantCtx, tx); terr != nil {
				return fmt.Errorf("apply tenant: %w", terr)
			}
			if s.afterBegin != nil {
				s.afterBegin(attempt)
			}
			var perr error
			newRecord, deduped, reason, perr = s.persist(tenantCtx, tx, p, LedgerOptions{})
			if perr == nil && s.beforeCommit != nil {
				s.beforeCommit(attempt)
			}
			return perr
		})
	})
	if err != nil {
		return Receipt{}, s.auditPersistFailure(ctx, p, err), err
	}

	decision = DecisionAccepted
	if deduped {
		decision = DecisionDeduplicated
	}
	s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, decision, reason, newRecord.ID)
	return receiptFor(cred, newRecord, deduped), decision, nil
}

// LedgerOptions overrides ledger columns a domain writer owns. The zero
// value keeps the push-path defaults: monthly freshness, no valid_until.
type LedgerOptions struct {
	FreshnessClass dbx.EvidenceFreshnessClass
	ValidUntil     time.Time
	// ProposalKey lets the record use ProposalKeyPrefix. Only the MCP
	// proposal appliers set it.
	ProposalKey bool
}

// ProcessInTx is the in-transaction variant of Process, for domain
// writers whose evidence record must commit atomically with their own
// rows: a change approval or verification, an incident postmortem, a
// personnel-security item completion, an access-review completion
// (#1830). It runs every check Process runs (required fields, observed_at
// skew, payload size, registered kind, schema validation, redaction,
// credential kind scope and scope predicate, canonical hash, idempotency)
// and writes the record into the caller's transaction instead of its own.
//
// tx must already carry the tenant GUC for cred.TenantID, and ctx must
// carry the same tenant. tx must be READ COMMITTED, the pgx default: the
// concurrent-freeze check needs a snapshot taken after the freeze lock, and
// any other level fails the call with ErrIsolationLevel (#3060).
//
// When an audit period froze after tx began, ProcessInTx returns
// ErrConcurrentFreeze and audits rejected_concurrent_freeze. Nothing was
// written: the caller rolls back, and its handler answers 409
// concurrent_freeze so the client retries the whole operation.
//
// Audit rows land as follows:
//
//   - a refusal is audited in its own short transaction, so the
//     rejected_* row survives the caller rolling back on the returned
//     error (the #1751 contract: a backdated record is refused AND leaves
//     an audit row);
//   - an accepted or deduplicated record is audited inside tx, so the
//     audit row and the ledger row commit or roll back together. A failed
//     audit insert fails the call. Its external audit-sink event waits in
//     the AuditOutbox ctx carries (WithAuditOutbox) until the caller
//     flushes it after Commit; ctx without one fails with ErrNoAuditOutbox.
//
// Connections: the accepted path does all its database work on tx. The
// schema registry reads a tenant's redaction rules, and a schema it has not
// cached, on tx too, so registration, validation and redaction lookups take
// no second connection. A refusal does take one, for the audit row
// that must outlive the caller's rollback; auditWriteTimeout bounds that
// wait, so a pool exhausted by callers each holding a transaction delays
// the refusal (and may drop its audit row) but cannot deadlock it.
//
// Domain stores must not call dbx.InsertEvidenceRecord or raw-insert into
// evidence_records; TestNoDirectEvidenceLedgerWrites enforces that.
func (s *Service) ProcessInTx(ctx context.Context, tx pgx.Tx, rec *evidencev1.EvidenceRecord, cred credstore.Credential, opts LedgerOptions) (Receipt, Decision, error) {
	if s == nil {
		// A domain store built without an ingest service fails closed
		// rather than writing the ledger some other way.
		return Receipt{}, DecisionRejectedInternalError, ErrUnavailable
	}
	if tx == nil {
		return Receipt{}, DecisionRejectedInternalError, errors.New("ingest: ProcessInTx needs a transaction")
	}
	outbox := auditOutboxFrom(ctx)
	if outbox == nil {
		return Receipt{}, DecisionRejectedInternalError, ErrNoAuditOutbox
	}
	if tenant, terr := tenancy.TenantFromContext(ctx); terr != nil || !strings.EqualFold(tenant, cred.TenantID) {
		return Receipt{}, DecisionRejectedUnauthenticated, errors.New("ingest: context tenant does not match credential tenant")
	}
	pre := s
	if opts.ProposalKey {
		cp := *s
		cp.proposalKey = true
		pre = &cp
	}
	p, decision, err := pre.prepare(redact.WithTx(ctx, tx), rec, cred, pgtype.UUID{})
	if err != nil {
		return Receipt{}, decision, err
	}
	if s.afterBegin != nil {
		// The caller's transaction is open; this call is its only attempt.
		s.afterBegin(1)
	}
	newRecord, deduped, reason, err := s.persist(ctx, tx, p, opts)
	if err != nil {
		return Receipt{}, s.auditPersistFailure(ctx, p, err), err
	}
	decision = DecisionAccepted
	if deduped {
		decision = DecisionDeduplicated
	}
	entry, err := insertAudit(ctx, dbx.New(tx), cred, rec.IdempotencyKey, rec.EvidenceKind, decision, reason, newRecord.ID, s.importBatchID())
	if err != nil {
		return Receipt{}, DecisionRejectedInternalError, fmt.Errorf("ingest: audit row: %w", err)
	}
	outbox.add(entry)
	return receiptFor(cred, newRecord, deduped), decision, nil
}

// Check runs every pre-write check Process runs on rec's content (required
// fields, owner-only kind, observed_at skew, size, registered kind, schema)
// and writes nothing, not even a rejected_* audit row. It applies no
// credential kind scope or scope predicate: those bind whoever later pushes
// the record. The MCP proposal store uses it to refuse, when a proposal is
// filed, a record that could never be ingested (#3228), so it accepts
// ProposalKeyPrefix. rec may be changed
// by redaction, so pass one built for the check.
func (s *Service) Check(ctx context.Context, tenantID string, rec *evidencev1.EvidenceRecord) error {
	quiet := *s
	quiet.noAudit = true
	quiet.proposalKey = true
	_, _, err := quiet.prepare(ctx, rec, credstore.Credential{TenantID: tenantID}, pgtype.UUID{})
	return err
}

// Redact replaces rec's payload with the form a write would store under
// the redaction rules of rec's kind, so a record can be compared with a
// stored one. It checks and writes nothing.
func (s *Service) Redact(ctx context.Context, tenantID string, rec *evidencev1.EvidenceRecord) error {
	lookup, ok := s.valid.(RedactionLookup)
	if !ok {
		return nil
	}
	rules, err := lookup.RedactionRulesFor(ctx, tenantID, rec.GetEvidenceKind(), rec.GetSchemaVersion())
	if errors.Is(err, schemaregistry.ErrSchemaUnusable) {
		return fmt.Errorf("%w: %w", ErrSchemaUnusable, err)
	}
	if err != nil {
		return fmt.Errorf("%w: redaction lookup: %w", ErrRegistryUnavailable, err)
	}
	if len(rules) == 0 {
		return nil
	}
	redacted, err := redact.Apply(rec.GetPayload(), rules)
	if err != nil {
		return fmt.Errorf("ingest: redaction apply: %w", err)
	}
	rec.Payload = redacted
	return nil
}

// Trial returns a copy of s that writes no audit row of its own, for a
// ProcessInTx whose transaction is always rolled back: the MCP proposal
// page shows what an ingest would store (#3229).
func (s *Service) Trial() *Service {
	quiet := *s
	quiet.noAudit = true
	return &quiet
}

// registrationLookup is a TenantAwareRegistry that also says when it could
// not look. schemaregistry.Service satisfies it.
type registrationLookup interface {
	LookupRegistered(ctx context.Context, tenantID, kind, version string) (bool, error)
}

// registryUnavailable audits a failed registry read and returns the
// retryable refusal. The cause is logged only: the error reaches the client.
func (s *Service) registryUnavailable(ctx context.Context, rec *evidencev1.EvidenceRecord,
	cred credstore.Credential, recordID pgtype.UUID, what string, cause error) error {
	slog.WarnContext(ctx, "ingest: "+what+" failed", "evidence_kind", rec.EvidenceKind,
		"schema_version", rec.SchemaVersion, "error", cause.Error())
	s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError,
		what+" failed", recordID)
	return fmt.Errorf("%w: %s failed", ErrRegistryUnavailable, what)
}

// lookupRefusal audits and classifies a registry lookup that returned
// cause. Only a failed read is retryable: a broken registration, or one that
// is gone, would refuse the same record every time.
func (s *Service) lookupRefusal(ctx context.Context, rec *evidencev1.EvidenceRecord,
	cred credstore.Credential, recordID pgtype.UUID, what string, cause error) (Decision, error) {
	switch {
	case errors.Is(cause, schemaregistry.ErrSchemaUnusable):
		slog.WarnContext(ctx, "ingest: stored schema cannot be used", "evidence_kind", rec.EvidenceKind,
			"schema_version", rec.SchemaVersion, "error", cause.Error())
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedSchemaUnusable,
			cause.Error(), recordID)
		// The cause describes the tenant's own schema, never the payload.
		return DecisionRejectedSchemaUnusable, fmt.Errorf("%w: %v", ErrSchemaUnusable, cause)
	case errors.Is(cause, schemaregistry.ErrUnknownKind):
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedUnknownKind,
			fmt.Sprintf("kind=%s version=%s", rec.EvidenceKind, rec.SchemaVersion), recordID)
		return DecisionRejectedUnknownKind, fmt.Errorf("%w: %s/%s", ErrUnknownKind, rec.EvidenceKind, rec.SchemaVersion)
	}
	return DecisionRejectedInternalError, s.registryUnavailable(ctx, rec, cred, recordID, what, cause)
}

// ReadingRulesOnce returns a copy of s that reads each kind and version's
// redaction rules once and reuses them. Build one per transaction and use it
// from one goroutine.
func (s *Service) ReadingRulesOnce() *Service {
	copy := *s
	copy.rulesRead = map[[3]string][]string{}
	return &copy
}

func (s *Service) redactionRules(ctx context.Context, lookup RedactionLookup, tenantID, kind, version string) ([]string, error) {
	key := [3]string{tenantID, kind, version}
	if rules, ok := s.rulesRead[key]; ok {
		return rules, nil
	}
	rules, err := lookup.RedactionRulesFor(ctx, tenantID, kind, version)
	if err == nil && s.rulesRead != nil {
		s.rulesRead[key] = rules
	}
	return rules, err
}

// prepared is a record that passed every pre-write check, with the
// derived ledger columns computed once.
type prepared struct {
	rec               *evidencev1.EvidenceRecord
	cred              credstore.Credential
	recordID          pgtype.UUID
	observed          time.Time
	observedAtNanos   int64
	payloadJSON       []byte
	hash              string
	scopeCanonical    []byte
	provenance        []byte
	sourceAttribution []byte
	controlID         pgtype.UUID
	result            dbx.EvidenceResult
}

// prepare runs the pre-write stage shared by Process and ProcessInTx
// (steps 1-7 in Process's doc). Every refusal is audited in its own
// transaction before it returns.
func (s *Service) prepare(ctx context.Context, rec *evidencev1.EvidenceRecord, cred credstore.Credential, recordID pgtype.UUID) (*prepared, Decision, error) {
	receivedAt := s.clock()

	if rec == nil {
		s.writeAudit(ctx, cred, "", "", DecisionRejectedValidation, "nil record", recordID)
		return nil, DecisionRejectedValidation, fmt.Errorf("%w: record is nil", ErrMissingField)
	}

	// Anonymous credential (no tenant) must never reach Process; the
	// auth middleware rejects unauthenticated requests upstream. Defensive
	// belt-and-braces check.
	if cred.TenantID == "" {
		return nil, DecisionRejectedUnauthenticated, fmt.Errorf("ingest: credential has no tenant")
	}

	if msg := missingField(rec); msg != "" {
		s.writeAudit(ctx, cred, rec.GetIdempotencyKey(), rec.GetEvidenceKind(), DecisionRejectedValidation, msg, recordID)
		return nil, DecisionRejectedValidation, fmt.Errorf("%w: %s", ErrMissingField, msg)
	}

	// #2873: an owner-only kind comes only from its platform handler.
	if err := s.refuseOwnedKind(ctx, rec, cred, recordID); err != nil {
		return nil, DecisionRejectedScopeViolation, err
	}
	if err := s.refuseReservedKey(ctx, rec, cred, recordID); err != nil {
		return nil, DecisionRejectedValidation, err
	}

	// AC-8: observed_at skew check (replay protection).
	observed := rec.GetObservedAt().AsTime()
	skew := observed.Sub(receivedAt)
	if !s.observedAtSkewAllowed(skew) {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedObservedAtSkew,
			fmt.Sprintf("observed_at skew %s > %s", skew, MaxObservedAtSkew), recordID)
		return nil, DecisionRejectedObservedAtSkew, fmt.Errorf("%w: skew=%s limit=%s", ErrObservedAtSkew, skew, MaxObservedAtSkew)
	}

	// AC-6 partial: oversize gate (slice 036 will redirect to S3).
	//
	// Slice 015 D2 invariant order: size-check → schema-validate → redact
	// → hash → write. The pre-redact marshal here serves the first two
	// steps. On the no-redaction-rules path these bytes are also reused
	// for the ledger write below (single marshal — already optimal). On
	// the redaction-rules path these bytes are discarded after schema
	// validation; a second marshal is issued via `s.marshalLedger` AFTER
	// redact runs (slice 379 closes the double-marshal F-ING-1 by routing
	// the bytes-we-keep marshal through that explicit seam, so AC-1 +
	// AC-8 can count "marshals whose output is retained" and assert == 1
	// on the redaction-bearing code path).
	//
	// P0-3: the size-check is enforced on the pre-redact bytes. The
	// redactor REPLACES scalar leaves with the short literal Marker
	// (`<<REDACTED>>`); the redacted form is strictly equal-or-smaller
	// in byte length than the unredacted form, so a passing pre-redact
	// size check guarantees a passing post-redact size check. No
	// post-redact size check is needed.
	payloadJSON, err := protojson.Marshal(rec.GetPayload())
	if err != nil {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedValidation, "payload marshal failed", recordID)
		return nil, DecisionRejectedValidation, fmt.Errorf("%w: payload marshal failed", ErrValidation)
	}
	if len(payloadJSON) > MaxPayloadBytes && rec.PayloadUri == nil {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedOversized,
			fmt.Sprintf("payload %d > %d bytes", len(payloadJSON), MaxPayloadBytes), recordID)
		return nil, DecisionRejectedOversized, fmt.Errorf("%w: %d > %d bytes", ErrOversized, len(payloadJSON), MaxPayloadBytes)
	}

	// AC-1 + anti-criterion: schemaless push rejected via slice-014 hook.
	// Slice 015 adds the tenant-aware probe: tenant-private kinds
	// (used by AC-6 redaction tests, and by any operator who registers
	// a private kind via POST /v1/schemas) are honored here. The
	// global-only IsRegistered cache would reject them as unknown.
	registered := false
	if probe, ok := s.valid.(registrationLookup); ok {
		found, lerr := probe.LookupRegistered(ctx, cred.TenantID, rec.EvidenceKind, rec.SchemaVersion)
		if lerr != nil {
			decision, err := s.lookupRefusal(ctx, rec, cred, recordID, "schema lookup", lerr)
			return nil, decision, err
		}
		registered = found
	} else if probe, ok := s.valid.(TenantAwareRegistry); ok {
		registered = probe.IsRegisteredForTenant(ctx, cred.TenantID, rec.EvidenceKind, rec.SchemaVersion)
	} else {
		registered = s.valid.IsRegistered(rec.EvidenceKind, rec.SchemaVersion)
	}
	if !registered {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedUnknownKind,
			fmt.Sprintf("kind=%s version=%s", rec.EvidenceKind, rec.SchemaVersion), recordID)
		return nil, DecisionRejectedUnknownKind, fmt.Errorf("%w: %s/%s", ErrUnknownKind, rec.EvidenceKind, rec.SchemaVersion)
	}
	if err := s.valid.ValidatePayload(ctx, cred.TenantID, rec.EvidenceKind, rec.SchemaVersion, payloadJSON); err != nil {
		if errors.Is(err, schemaregistry.ErrRegistryReadFailed) || errors.Is(err, schemaregistry.ErrSchemaUnusable) {
			decision, rerr := s.lookupRefusal(ctx, rec, cred, recordID, "schema read", err)
			return nil, decision, rerr
		}
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedValidation, err.Error(), recordID)
		return nil, DecisionRejectedValidation, fmt.Errorf("%w: %v", ErrValidation, err)
	}

	// AC-6 (slice 015): apply per-kind redaction rules BEFORE hashing so
	// the ledger never stores the unredacted payload and idempotency
	// dedup compares hashes of redacted forms (deterministic given the
	// same rules). When the validator does not implement RedactionLookup,
	// we treat it as "no rules" — this keeps the slice-013 InMemory
	// fallback unchanged.
	//
	// Anti-criterion (P0-2): we never log the raw payloadJSON here. The
	// only error path through this block surfaces the rule string or
	// the redactor's own error, not the payload.
	//
	// Slice 379 (F-ING-1 closure): when redaction rules apply, we DISCARD
	// the pre-redact `payloadJSON` (it served its purpose for size-check
	// and schema-validation above), redact in-place on the unmarshaled
	// proto, then issue a single marshal-of-record through `s.marshalLedger`
	// to produce the bytes that land in the ledger and feed the hash.
	// On the no-rules path, `payloadJSON` already IS the bytes-of-record
	// (the pre-redact marshal serves all three purposes — single marshal,
	// already optimal).
	if lookup, ok := s.valid.(RedactionLookup); ok {
		rules, rerr := s.redactionRules(ctx, lookup, cred.TenantID, rec.EvidenceKind, rec.SchemaVersion)
		if rerr != nil {
			decision, err := s.lookupRefusal(ctx, rec, cred, recordID, "redaction lookup", rerr)
			return nil, decision, err
		}
		if len(rules) > 0 {
			redacted, aerr := redact.Apply(rec.Payload, rules)
			if aerr != nil {
				s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError,
					"redaction apply: "+aerr.Error(), recordID)
				return nil, DecisionRejectedInternalError, fmt.Errorf("ingest: redaction apply: %w", aerr)
			}
			rec.Payload = redacted
			// The pre-redact `payloadJSON` is discarded here; the next
			// reference to `payloadJSON` is the post-redact bytes from
			// `s.marshalLedger`. The unredacted form is unreferenced and
			// GC-eligible immediately. AC-1: this is the ONE marshal
			// whose output is retained on the redaction-bearing code
			// path; the test seam counts calls to `s.marshalLedger`
			// and asserts == 1.
			redactedJSON, merr := s.marshalLedger(redacted)
			if merr != nil {
				s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError,
					"payload re-marshal after redact", recordID)
				return nil, DecisionRejectedInternalError, fmt.Errorf("ingest: redacted re-marshal: %w", merr)
			}
			payloadJSON = redactedJSON
		}
	}

	// Credential scope enforcement: AC anti-criterion "no cross-credential
	// kind escalation". A credential issued with a non-empty Kinds list
	// may only push records of those kinds. Empty Kinds means "any kind"
	// (legacy bootstrap credential).
	if len(cred.Kinds) > 0 && !contains(cred.Kinds, rec.EvidenceKind) {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedScopeViolation,
			fmt.Sprintf("credential %s not authorized for kind %s", cred.ID, rec.EvidenceKind), recordID)
		return nil, DecisionRejectedScopeViolation, fmt.Errorf("%w: kind=%s", ErrScopeViolation, rec.EvidenceKind)
	}

	// Credential scope_predicate (#2435): the internal/scope grammar,
	// stored as JSONB. "{}" is unrestricted; every cell the record's
	// scope spans must satisfy the predicate; a malformed predicate
	// denies. See scope.MatchRecordScope.
	if !scope.IsUnrestrictedPredicate(cred.ScopePredicate) {
		ok, perr := scopeSatisfiesPredicate(rec.GetScope(), cred.ScopePredicate)
		if !ok {
			if perr != nil {
				s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedScopeViolation,
					fmt.Sprintf("scope_predicate %q is invalid: %v", cred.ScopePredicate, perr), recordID)
				return nil, DecisionRejectedScopeViolation, fmt.Errorf("%w: invalid predicate=%q: %v", ErrScopeViolation, cred.ScopePredicate, perr)
			}
			s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedScopeViolation,
				fmt.Sprintf("scope_predicate %q not satisfied", cred.ScopePredicate), recordID)
			return nil, DecisionRejectedScopeViolation, fmt.Errorf("%w: predicate=%q", ErrScopeViolation, cred.ScopePredicate)
		}
	}

	// Hash the canonicalized record (canonjson handles deterministic
	// proto serialization). The hash covers the FULL proto including the
	// wire `scope` — this is the EVIDENCE_SDK receipt-hash contract clients
	// reproduce, and it is unchanged by slice 474.
	hash, err := canonjson.HashRecord(rec)
	if err != nil {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError, "canonjson: "+err.Error(), recordID)
		return nil, DecisionRejectedInternalError, fmt.Errorf("ingest: hash: %w", err)
	}

	// Slice 474: persist the canonical (sorted) wire scope the hash was
	// computed over so `atlas evidence verify` (slice 464) can reconstruct
	// the exact record and recompute an identical hash. The ledger
	// previously dropped the wire scope (only an empty scope_id column),
	// which is precisely why a freshly-ingested record failed the verify
	// walk. This does NOT change the hash semantics — it only records the
	// input so the verify is faithful.
	scopeCanonical, err := canonjson.MarshalCanonicalScope(rec.GetScope())
	if err != nil {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedInternalError, "canonjson scope: "+err.Error(), recordID)
		return nil, DecisionRejectedInternalError, fmt.Errorf("ingest: canonical scope: %w", err)
	}

	// Slice 633: persist the LOSSLESS wire observed_at as a nanosecond
	// integer. The `observed_at` TIMESTAMPTZ column below is microsecond
	// precision (Postgres) and truncates sub-microsecond nanoseconds, but
	// the content-hash covered the full nanosecond proto Timestamp. Without
	// a lossless column the verify walk reconstructs a microsecond-truncated
	// observed_at and recomputes a divergent hash (the slice-474 residual
	// regression this slice closes — scope was the field 474 fixed,
	// observed_at is the field it missed). This does NOT change the hash:
	// it records the hash's timestamp input so verify is faithful.
	observedAtNanos := observed.UnixNano()

	// Provenance JSONB. EVIDENCE_SDK §4.7 lists the canonical fields. We
	// record what the server observed, not what the client claimed (the
	// client claim is on rec.SourceAttribution and is preserved separately).
	provenance := map[string]any{
		"ingestion_path":   s.path,
		"credential_id":    cred.ID,
		"credential_type":  credentialType(cred),
		"received_at":      receivedAt.Format(time.RFC3339Nano),
		"endpoint_version": "v1",
		"schema_version":   rec.SchemaVersion,
	}
	if b := s.importBatch; b != nil {
		provenance["import_batch_id"] = b.ID.String()
		provenance["import_source"] = b.Source
		provenance["importer"] = b.Importer
	}
	provenanceBytes, _ := json.Marshal(provenance)

	sourceAttribJSON, _ := json.Marshal(map[string]any{
		"actor_type": rec.GetSourceAttribution().GetActorType(),
		"actor_id":   rec.GetSourceAttribution().GetActorId(),
		"session_id": rec.GetSourceAttribution().GetSessionId(),
	})

	// Try parsing control_id as a UUID. If it parses, set both columns.
	// If not (e.g., "scf:VPM-06"), leave control_id NULL and set
	// control_ref only. A routed kind (#2924) is never bound: it reaches
	// every control that queries its kind, and the wire control_id stays
	// in control_ref as provenance only.
	var controlID pgtype.UUID
	if u, perr := uuid.Parse(rec.ControlId); perr == nil && !routed.Kind(rec.EvidenceKind) {
		controlID = pgtype.UUID{Bytes: u, Valid: true}
	}

	// Map the proto Result to the SQL enum value.
	resultEnum, ok := protoResultToEnum(rec.Result)
	if !ok {
		s.writeAudit(ctx, cred, rec.IdempotencyKey, rec.EvidenceKind, DecisionRejectedValidation,
			"unrecognized result enum", recordID)
		return nil, DecisionRejectedValidation, fmt.Errorf("%w: result=%s", ErrMissingField, rec.Result)
	}

	return &prepared{
		rec:               rec,
		cred:              cred,
		recordID:          recordID,
		observed:          observed,
		observedAtNanos:   observedAtNanos,
		payloadJSON:       payloadJSON,
		hash:              hash,
		scopeCanonical:    scopeCanonical,
		provenance:        provenanceBytes,
		sourceAttribution: sourceAttribJSON,
		controlID:         controlID,
		result:            resultEnum,
	}, DecisionUnknown, nil
}

// persist runs the write stage shared by Process and ProcessInTx inside
// tx, which already carries the tenant GUC: the idempotency lookup, then
// the append-only INSERT. It returns the ledger row, whether it was a
// deduplicated hit on an existing record, and the reason_code for the
// accepted audit row ("" unless the control link was redirected, #1910).
func (s *Service) persist(ctx context.Context, tx pgx.Tx, p *prepared, opts LedgerOptions) (dbx.EvidenceRecord, bool, string, error) {
	q := dbx.New(tx)

	// AC-3 / AC-4: idempotency lookup.
	idemKey := p.rec.IdempotencyKey
	lookup := dbx.GetEvidenceRecordByIdempotencyParams{
		TenantID:       pgUUID(p.cred.TenantID),
		IdempotencyKey: &idemKey,
	}
	existing, lerr := q.GetEvidenceRecordByIdempotency(ctx, lookup)
	if lerr == nil {
		// A row already exists for this idempotency_key. Either the
		// hash matches (deduplicate, return original receipt) or it
		// doesn't (reject with 409).
		if existing.Hash != p.hash {
			return dbx.EvidenceRecord{}, false, "", ErrIdempotencyMismatch
		}
		return existing, true, "", nil
	} else if !errors.Is(lerr, pgx.ErrNoRows) {
		return dbx.EvidenceRecord{}, false, "", fmt.Errorf("idempotency lookup: %w", lerr)
	}

	// AC-1: append the record.
	insertRecordID := p.recordID
	if !insertRecordID.Valid {
		insertRecordID = pgUUID(uuid.New().String())
	}
	freshness := dbx.EvidenceFreshnessClassMonthly // default; tightened by control bundle in slice 016
	if opts.FreshnessClass != "" {
		freshness = opts.FreshnessClass
	}
	validUntil := pgtype.Timestamptz{}
	if !opts.ValidUntil.IsZero() {
		validUntil = pgtype.Timestamptz{Time: opts.ValidUntil, Valid: true}
	}

	// #2100: a control_id that is not a UUID may be a control bundle ID
	// (what `atlas-cli controls upload` and the catalog show). Resolve it
	// to the tenant's active control so the record links; before this the
	// row kept only control_ref, which every reader matches against the
	// control's UUID, so the evidence never reached the control. A value
	// naming no bundle (e.g. "scf:VPM-06") stays a free-form control_ref.
	// control_ref keeps the wire value either way: verify rebuilds the
	// hashed record from it.
	controlID := p.controlID
	if !controlID.Valid && p.rec.ControlId != "" && !routed.Kind(p.rec.EvidenceKind) {
		ctrl, cerr := q.GetActiveControlByBundleID(ctx, dbx.GetActiveControlByBundleIDParams{
			TenantID: pgUUID(p.cred.TenantID),
			BundleID: p.rec.ControlId,
		})
		switch {
		case cerr == nil:
			controlID = ctrl.ID
		case !errors.Is(cerr, pgx.ErrNoRows):
			return dbx.EvidenceRecord{}, false, "", fmt.Errorf("resolve control bundle id: %w", cerr)
		}
	}

	// #1910: a UUID naming a superseded control links to the head of its
	// bundle. Reads join through the active row, so evidence stored on the
	// superseded id was invisible. control_ref keeps the requested id (it
	// is the hashed, verified value; control_id is not hashed), so the
	// rewrite happens at insert and the ledger stays append-only. A bundle
	// with no active row should not exist; if one does, keep the requested
	// id rather than drop the record, and say so in the audit row.
	reason := ""
	if p.controlID.Valid {
		active, rerr := q.ResolveSupersededControlID(ctx, dbx.ResolveSupersededControlIDParams{
			TenantID: pgUUID(p.cred.TenantID),
			ID:       p.controlID,
		})
		switch {
		case rerr == nil && active.Valid:
			controlID = active
			reason = ReasonRedirectedSupersededControlID
		case rerr == nil:
			reason = ReasonSupersededControlIDNoActive
		case !errors.Is(rerr, pgx.ErrNoRows):
			return dbx.EvidenceRecord{}, false, "", fmt.Errorf("resolve superseded control id: %w", rerr)
		}
	}

	// #3038: the row's ingested_at is this transaction's start (DEFAULT
	// now(), the database clock), but it is visible only once the
	// transaction commits. Hold the tenant's freeze lock in shared mode
	// until then, so a freeze that has not hashed yet waits for this row.
	// Then refuse if a freeze already committed after the start: its
	// frozen_at is later than this row's ingested_at, so its frozen reads
	// would admit a row its hash never covered. The count is its own
	// statement so its snapshot is taken after the lock is granted, which
	// holds under READ COMMITTED only (CheckNoFreezeSinceTxStart, #3060).
	if err := q.LockTenantEvidenceFreezeShared(ctx, pgUUID(p.cred.TenantID)); err != nil {
		return dbx.EvidenceRecord{}, false, "", fmt.Errorf("lock tenant evidence freeze: %w", err)
	}
	if err := CheckNoFreezeSinceTxStart(ctx, q, pgUUID(p.cred.TenantID)); err != nil {
		return dbx.EvidenceRecord{}, false, "", err
	}

	observedAtNanos := p.observedAtNanos
	params := dbx.InsertEvidenceRecordParams{
		ID:                insertRecordID,
		TenantID:          pgUUID(p.cred.TenantID),
		ControlID:         controlID,
		ControlRef:        p.rec.ControlId,
		ScopeID:           pgtype.UUID{},
		ObservedAt:        pgtype.Timestamptz{Time: p.observed, Valid: true},
		Provenance:        p.provenance,
		Result:            p.result,
		Payload:           p.payloadJSON,
		PayloadUri:        p.rec.PayloadUri,
		Hash:              p.hash,
		FreshnessClass:    freshness,
		ValidUntil:        validUntil,
		IdempotencyKey:    &idemKey,
		EvidenceKind:      ptrStr(p.rec.EvidenceKind),
		SchemaVersion:     ptrStr(p.rec.SchemaVersion),
		CredentialID:      ptrStr(p.cred.ID),
		IngestionPath:     s.path,
		SourceAttribution: p.sourceAttribution,
		ScopeCanonical:    p.scopeCanonical,
		ObservedAtNanos:   &observedAtNanos,
	}
	// The INSERT runs under a savepoint: a lost idempotency race trips the
	// UNIQUE index, and outside a savepoint Postgres would abort the whole
	// transaction, the caller's included under ProcessInTx, before the
	// re-fetch below could run.
	var inserted dbx.EvidenceRecord
	ierr := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var err error
		inserted, err = dbx.New(sp).InsertEvidenceRecord(ctx, params)
		return err
	})
	if ierr != nil {
		// Race: a concurrent push with the same idempotency_key won.
		// Re-fetch and treat as dedup if the hash matches.
		var pgErr *pgconn.PgError
		if errors.As(ierr, &pgErr) && pgErr.Code == pgErrUniqueViolation {
			existing, gerr := q.GetEvidenceRecordByIdempotency(ctx, lookup)
			if gerr == nil {
				if existing.Hash != p.hash {
					return dbx.EvidenceRecord{}, false, "", ErrIdempotencyMismatch
				}
				return existing, true, "", nil
			}
		}
		return dbx.EvidenceRecord{}, false, "", fmt.Errorf("insert evidence: %w", ierr)
	}
	return inserted, false, reason, nil
}

// auditPersistFailure audits a write-stage failure in its own transaction
// and returns the decision it recorded.
func (s *Service) auditPersistFailure(ctx context.Context, p *prepared, err error) Decision {
	if errors.Is(err, ErrIdempotencyMismatch) {
		s.writeAudit(ctx, p.cred, p.rec.IdempotencyKey, p.rec.EvidenceKind, DecisionRejectedIdempotencyMismatch,
			"hash mismatch for idempotency_key", p.recordID)
		return DecisionRejectedIdempotencyMismatch
	}
	if errors.Is(err, ErrConcurrentFreeze) {
		// #3060: a refusal the caller retries, not a server fault.
		s.writeAudit(ctx, p.cred, p.rec.IdempotencyKey, p.rec.EvidenceKind, DecisionRejectedConcurrentFreeze,
			"audit period frozen while the write's transaction was open", p.recordID)
		return DecisionRejectedConcurrentFreeze
	}
	s.writeAudit(ctx, p.cred, p.rec.IdempotencyKey, p.rec.EvidenceKind, DecisionRejectedInternalError, err.Error(), p.recordID)
	return DecisionRejectedInternalError
}

func receiptFor(cred credstore.Credential, rec dbx.EvidenceRecord, deduped bool) Receipt {
	r := Receipt{
		RecordID:     uuid.UUID(rec.ID.Bytes).String(),
		Hash:         rec.Hash,
		IngestedAt:   rec.IngestedAt.Time,
		CredentialID: cred.ID,
		Deduplicated: deduped,
	}
	if rec.ControlID.Valid {
		r.LinkedControlID = uuid.UUID(rec.ControlID.Bytes).String()
	}
	return r
}

// writeAudit lands one row in evidence_audit_log. Best-effort: a failure
// here is logged via the returned error from Process if relevant, but
// never blocks the calling decision (we already reached a verdict).
//
// The write runs in its own short-lived transaction with the tenant GUC
// set so RLS allows the INSERT. If the caller has no tenant — e.g., the
// auth interceptor rejected before Process ran — the audit row is
// silently dropped (callers of Process always have a tenant; the
// belt-and-braces "no tenant" branch returns before writeAudit fires).
func (s *Service) writeAudit(ctx context.Context, cred credstore.Credential, idem, kind string, decision Decision, reason string, recordID pgtype.UUID) {
	if s.noAudit {
		return
	}
	if cred.TenantID == "" {
		return
	}
	// Defensive: writeAudit is intentionally best-effort. A nil pool
	// (only possible in same-package unit tests that exercise pre-DB
	// branches via the marshal seam — slice 379) means "skip the audit
	// write" rather than panic. Production constructors guarantee a
	// non-nil pool via `New()`.
	if s.pool == nil {
		return
	}
	// Detach from the request context (the verdict is already reached;
	// the audit write must survive the caller returning) but bound the
	// detached context to auditWriteTimeout so a saturated pool can't
	// stack unbounded connect-attempts on the reject path (F-ING-2).
	tenantCtx, terr := tenancy.WithTenant(context.WithoutCancel(ctx), cred.TenantID)
	if terr != nil {
		return
	}
	tenantCtx, cancel := context.WithTimeout(tenantCtx, auditWriteTimeout)
	defer cancel()
	var entry unifiedlog.Entry
	err := pgx.BeginTxFunc(tenantCtx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if terr := tenancy.ApplyTenant(tenantCtx, tx); terr != nil {
			return terr
		}
		var ierr error
		entry, ierr = insertAudit(tenantCtx, dbx.New(tx), cred, idem, kind, decision, reason, recordID, s.importBatchID())
		return ierr
	})
	if err == nil {
		sink.EmitDefault(tenantCtx, entry)
	}
}

// insertAudit inserts one evidence_audit_log row through q and returns
// the external audit-sink event for it. The caller emits that event once
// the row's transaction commits: writeAudit after its own transaction,
// ProcessInTx through the caller's AuditOutbox (#1933).
func insertAudit(ctx context.Context, q *dbx.Queries, cred credstore.Credential, idem, kind string, decision Decision, reason string, recordID, importBatchID pgtype.UUID) (unifiedlog.Entry, error) {
	var idemPtr, kindPtr *string
	if idem != "" {
		idemPtr = &idem
	}
	if kind != "" {
		kindPtr = &kind
	}
	auditID := uuid.New()
	if _, err := q.InsertEvidenceAuditEntry(ctx, dbx.InsertEvidenceAuditEntryParams{
		ID:             pgUUID(auditID.String()),
		TenantID:       pgUUID(cred.TenantID),
		CredentialID:   cred.ID,
		Decision:       decision.String(),
		ReasonCode:     truncate(reason, 1024),
		IdempotencyKey: idemPtr,
		EvidenceKind:   kindPtr,
		RecordID:       recordID,
		ImportBatchID:  importBatchID,
	}); err != nil {
		return unifiedlog.Entry{}, err
	}
	// Slice 126: the audit row's external-sink event. The canonical
	// Entry shape mirrors slice 124's unifiedlog.Entry; payload fields
	// not present on the per-domain table land in PayloadJSON. Emitting
	// is non-blocking and never fails the ingest path.
	tenantUUID, _ := uuid.Parse(cred.TenantID)
	recordIDStr := ""
	if recordID.Valid {
		recordIDStr = uuid.UUID(recordID.Bytes).String()
	}
	fields := map[string]any{
		"credential_id":   cred.ID,
		"idempotency_key": idem,
		"evidence_kind":   kind,
		"reason_code":     truncate(reason, 1024),
	}
	if importBatchID.Valid {
		fields["import_batch_id"] = uuid.UUID(importBatchID.Bytes).String()
	}
	payload, _ := json.Marshal(fields)
	return unifiedlog.Entry{
		OccurredAt:    time.Now().UTC(),
		ActorID:       cred.ID,
		TenantID:      tenantUUID,
		Kind:          unifiedlog.KindEvidence,
		TargetType:    "evidence_record",
		TargetID:      recordIDStr,
		Action:        decision.String(),
		RowID:         auditID,
		SubjectModule: unifiedlog.SubjectModuleCore,
		PayloadJSON:   payload,
	}, nil
}

// missingField mirrors slice 003's check; duplicating it here keeps the
// ingest package self-contained against future proto evolution.
func missingField(r *evidencev1.EvidenceRecord) string {
	switch {
	case r.GetIdempotencyKey() == "":
		return "idempotency_key is required"
	case r.GetEvidenceKind() == "":
		return "evidence_kind is required"
	case r.GetSchemaVersion() == "":
		return "schema_version is required"
	case r.GetControlId() == "" && !routed.Kind(r.GetEvidenceKind()):
		// #2924: a routed kind is bound to no control, so it may omit one.
		return "control_id is required"
	case len(r.GetScope()) == 0:
		return "scope is required (at least one dimension)"
	case r.GetObservedAt() == nil:
		return "observed_at is required"
	case r.GetResult() == evidencev1.Result_RESULT_UNSPECIFIED:
		return "result is required"
	case r.GetPayload() == nil:
		return "payload is required"
	case r.GetSourceAttribution() == nil:
		return "source_attribution is required"
	}
	for _, d := range r.GetScope() {
		if d.GetKey() == "" {
			return "scope dimension key is required"
		}
		if len(d.GetValues()) == 0 {
			return "scope dimension values is required"
		}
	}
	return ""
}

// scopeSatisfiesPredicate evaluates a credential's scope_predicate against
// a record's scope with scope.MatchRecordScope. A malformed predicate
// returns false with a non-nil error.
func scopeSatisfiesPredicate(dims []*evidencev1.ScopeDimension, predicate string) (bool, error) {
	have := make(map[string][]string, len(dims))
	for _, d := range dims {
		have[d.GetKey()] = append(have[d.GetKey()], d.GetValues()...)
	}
	return scope.MatchRecordScope(predicate, have)
}

// protoResultToEnum maps the proto Result enum to the SQL evidence_result
// enum. Returns ok=false on RESULT_UNSPECIFIED (caller treats as missing
// field, which the upstream missingField check already covers).
func protoResultToEnum(r evidencev1.Result) (dbx.EvidenceResult, bool) {
	switch r {
	case evidencev1.Result_RESULT_PASS:
		return dbx.EvidenceResultPass, true
	case evidencev1.Result_RESULT_FAIL:
		return dbx.EvidenceResultFail, true
	case evidencev1.Result_RESULT_NA:
		return dbx.EvidenceResultNa, true
	case evidencev1.Result_RESULT_INCONCLUSIVE:
		return dbx.EvidenceResultInconclusive, true
	}
	return dbx.EvidenceResultInconclusive, false
}

// ReceiptToProto returns the proto-shaped receipt the API handler returns.
func ReceiptToProto(r Receipt) *evidencev1.EvidenceReceipt {
	return &evidencev1.EvidenceReceipt{
		RecordId:        r.RecordID,
		Hash:            r.Hash,
		IngestedAt:      timestamppb.New(r.IngestedAt),
		CredentialId:    r.CredentialID,
		LinkedControlId: r.LinkedControlID,
	}
}

// ---- pg helpers ----

func pgUUID(s string) pgtype.UUID {
	u, err := uuid.Parse(s)
	if err != nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: u, Valid: true}
}

func ptrStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// AuditRefusedBatch writes a rejected_validation audit row for every record
// of a historical-import batch refused as a whole before any record was
// processed (#1742): a batch with records in a frozen audit period it did
// not name, for one. Each row carries the batch and reason. Best-effort,
// like every refusal audit.
func (s *Service) AuditRefusedBatch(ctx context.Context, recs []*evidencev1.EvidenceRecord, cred credstore.Credential, reason string) {
	for _, rec := range recs {
		s.writeAudit(ctx, cred, rec.GetIdempotencyKey(), rec.GetEvidenceKind(), DecisionRejectedValidation, reason, pgtype.UUID{})
	}
}
