//go:build integration

// Redaction rules for a kind and version are the union of the bundled
// schema's and the tenant's own.

package ingest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

type unionFixture struct {
	admin        *pgxpool.Pool
	app          *pgxpool.Pool
	family, kind string
	tenant       string
}

func newUnionFixture(t *testing.T) *unionFixture {
	t.Helper()
	admin := dbtest.NewMigratePool(t)
	family := "sample.t" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	f := &unionFixture{admin: admin, app: dbtest.NewAppPool(t), family: family, kind: family + ".v1"}
	f.tenant = dbtest.SeedTenant(t, admin, "evidence_records", "evidence_audit_log")
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM evidence_kind_schemas WHERE kind = $1`, f.kind)
	})
	return f
}

const unionProperties = `"note":{"type":"string"},"ref":{"type":"string"},` +
	`"detail":{"type":"object","properties":{"token":{"type":"string"},"label":{"type":"string"}}}`

// schema is a body for f's kind. extra is appended to the top level.
func (f *unionFixture) schema(semver, properties, extra string) []byte {
	return []byte(fmt.Sprintf(`{"type":"object","x-evidence-kind":%q,"x-semver":%q,"x-owner":"test",`+
		`"properties":{%s}%s}`, f.kind, semver, properties, extra))
}

func rulesKey(rules ...string) string {
	if len(rules) == 0 {
		return ""
	}
	return `,"x-redaction-rules":["` + strings.Join(rules, `","`) + `"]`
}

// bundle imports versions as platform schemas.
func (f *unionFixture) bundle(t *testing.T, versions map[string][]byte) {
	t.Helper()
	root := fstest.MapFS{}
	for semver, body := range versions {
		root[f.family+"/"+semver+".json"] = &fstest.MapFile{Data: body}
	}
	if _, _, err := schemaregistry.NewService(f.admin).ImportPlatformSchemas(context.Background(), root); err != nil {
		t.Fatalf("ImportPlatformSchemas: %v", err)
	}
}

// boot is a freshly started process.
func (f *unionFixture) boot(t *testing.T, pool *pgxpool.Pool) *schemaregistry.Service {
	t.Helper()
	svc := schemaregistry.NewService(pool)
	if err := svc.LoadFromDB(context.Background()); err != nil {
		t.Fatalf("LoadFromDB: %v", err)
	}
	return svc
}

func (f *unionFixture) register(t *testing.T, svc *schemaregistry.Service, tenant, semver string, body []byte) {
	t.Helper()
	if _, err := svc.Register(context.Background(), schemaregistry.RegisterRequest{
		TenantID: tenant, Kind: f.kind, Semver: semver, SchemaJSON: body,
		Owner: "test", IsAdmin: true, HasCredential: true, CreatedBy: "test",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
}

// collide registers tenant's own 1.1.0 with rules, then bundles 1.1.0 with
// its own rules, as a later release does.
func (f *unionFixture) collide(t *testing.T, tenantRules, bundledRules []string) {
	t.Helper()
	v10 := f.schema("1.0.0", unionProperties, "")
	f.bundle(t, map[string][]byte{"1.0.0": v10})
	f.register(t, f.boot(t, f.app), f.tenant, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey(tenantRules...)))
	f.bundle(t, map[string][]byte{
		"1.0.0": v10,
		"1.1.0": f.schema("1.1.0", unionProperties+`,"bundled_only":{"type":"string"}`, rulesKey(bundledRules...)),
	})
}

func (f *unionFixture) record(t *testing.T, payload map[string]any) *evidencev1.EvidenceRecord {
	t.Helper()
	p, err := structpb.NewStruct(payload)
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	return &evidencev1.EvidenceRecord{
		IdempotencyKey: uuid.NewString(), EvidenceKind: f.kind, SchemaVersion: "1.1.0",
		ControlId:  "scf:IAC-06",
		Scope:      []*evidencev1.ScopeDimension{{Key: "environment", Values: []string{"prod"}}},
		ObservedAt: timestamppb.New(time.Now().UTC()), Result: evidencev1.Result_RESULT_PASS,
		Payload:           p,
		SourceAttribution: &evidencev1.SourceAttribution{ActorType: "service", ActorId: "test"},
	}
}

func samplePayload() map[string]any {
	return map[string]any{
		"note": "plain-note-value", "ref": "keep-ref",
		"detail": map[string]any{"token": "plain-token-value", "label": "plain-label-value"},
	}
}

func (f *unionFixture) push(t *testing.T, svc *ingest.Service, tenant string) error {
	t.Helper()
	_, _, err := svc.Process(dbtest.WithTenantCtx(t, tenant), f.record(t, samplePayload()),
		credstore.Credential{ID: "test", TenantID: tenant})
	return err
}

// stored is every payload the ledger holds for tenant and f's kind.
func (f *unionFixture) stored(t *testing.T, tenant string) []string {
	t.Helper()
	rows, err := f.admin.Query(context.Background(),
		`SELECT payload::text FROM evidence_records WHERE tenant_id = $1 AND evidence_kind = $2`, tenant, f.kind)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	return out
}

func (f *unionFixture) onlyStored(t *testing.T, tenant string) string {
	t.Helper()
	got := f.stored(t, tenant)
	if len(got) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(got))
	}
	return got[0]
}

func assertPayload(t *testing.T, payload string, hidden, kept []string) {
	t.Helper()
	for _, v := range hidden {
		if strings.Contains(payload, v) {
			t.Errorf("%s stored in plain: %s", v, payload)
		}
	}
	for _, v := range kept {
		if !strings.Contains(payload, v) {
			t.Errorf("%s missing: %s", v, payload)
		}
	}
}

func TestRedaction_TenantRulesSurviveALaterBundledVersion(t *testing.T) {
	f := newUnionFixture(t)
	f.collide(t, []string{"$.note"}, nil)

	restarted := f.boot(t, f.app)
	svc := ingest.New(f.app, restarted)
	if err := f.push(t, svc, f.tenant); err != nil {
		t.Fatalf("Process: %v", err)
	}
	assertPayload(t, f.onlyStored(t, f.tenant),
		[]string{"plain-note-value"}, []string{redact.Marker, "keep-ref", "plain-token-value"})

	// Validation stays with the bundled schema, which types bundled_only.
	bad := f.record(t, map[string]any{"bundled_only": 5})
	_, _, err := svc.Process(dbtest.WithTenantCtx(t, f.tenant), bad, credstore.Credential{ID: "test", TenantID: f.tenant})
	if !errors.Is(err, ingest.ErrValidation) {
		t.Errorf("err = %v, want the bundled schema to reject", err)
	}

	// A read of a record stored before the fix hides the value too.
	shown, err := redact.Current(context.Background(), restarted, f.tenant, f.kind, "1.1.0",
		[]byte(`{"note":"plain-note-value"}`))
	if err != nil || strings.Contains(string(shown), "plain-note-value") {
		t.Errorf("read = %s, %v", shown, err)
	}
}

func TestRedaction_TenantWithoutRulesIsUnaffected(t *testing.T) {
	f := newUnionFixture(t)
	f.collide(t, []string{"$.note"}, []string{"$.detail.token"})
	other := dbtest.SeedTenant(t, f.admin, "evidence_records", "evidence_audit_log")

	svc := ingest.New(f.app, f.boot(t, f.app))
	if err := f.push(t, svc, f.tenant); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if err := f.push(t, svc, other); err != nil {
		t.Fatalf("Process other: %v", err)
	}
	assertPayload(t, f.onlyStored(t, f.tenant),
		[]string{"plain-note-value", "plain-token-value"}, []string{"plain-label-value"})
	assertPayload(t, f.onlyStored(t, other),
		[]string{"plain-token-value"}, []string{"plain-note-value", "plain-label-value"})
}

// A rule replaces the whole value, so of two rules on one field the one on
// the parent path is the stricter.
func TestRedaction_StricterRuleWins(t *testing.T) {
	for name, c := range map[string]struct{ tenant, bundled string }{
		"tenant broader":  {"$.detail", "$.detail.token"},
		"bundled broader": {"$.detail.token", "$.detail"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnionFixture(t)
			f.collide(t, []string{c.tenant}, []string{c.bundled})
			if err := f.push(t, ingest.New(f.app, f.boot(t, f.app)), f.tenant); err != nil {
				t.Fatalf("Process: %v", err)
			}
			assertPayload(t, f.onlyStored(t, f.tenant),
				[]string{"plain-token-value", "plain-label-value"}, []string{"plain-note-value"})
		})
	}
}

// A replica that is already running applies a rule as soon as the row holds
// it: nothing about the tenant's rules is cached.
func TestRedaction_RunningReplicaSeesNewAndChangedRules(t *testing.T) {
	f := newUnionFixture(t)
	f.bundle(t, map[string][]byte{"1.1.0": f.schema("1.1.0", unionProperties, "")})
	running := f.boot(t, f.app)
	svc := ingest.New(f.app, running)
	rules := func() []string {
		got, err := running.RedactionRulesFor(context.Background(), f.tenant, f.kind, "1.1.0")
		if err != nil {
			t.Fatalf("RedactionRulesFor: %v", err)
		}
		return got
	}
	if got := rules(); len(got) != 0 {
		t.Fatalf("rules = %v, want none", got)
	}
	// Registration refuses a bundled version, so only a replica still on the
	// old release can write this row; insert it as that replica would.
	if _, err := f.admin.Exec(context.Background(), `
		INSERT INTO evidence_kind_schemas
		    (id, tenant_id, kind, semver, major, minor, patch, schema_json, owner, default_scf_anchors, created_by)
		VALUES (gen_random_uuid(), $1, $2, '1.1.0', 1, 1, 0, $3, 'test', '{}', 'test')
	`, f.tenant, f.kind, f.schema("1.1.0", unionProperties, rulesKey("$.note"))); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if got := rules(); len(got) != 1 || got[0] != "$.note" {
		t.Fatalf("new rule: %v", got)
	}
	if _, err := f.admin.Exec(context.Background(),
		`UPDATE evidence_kind_schemas SET schema_json = $3 WHERE tenant_id = $1 AND kind = $2`,
		f.tenant, f.kind, f.schema("1.1.0", unionProperties, rulesKey("$.detail"))); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := f.push(t, svc, f.tenant); err != nil {
		t.Fatalf("Process: %v", err)
	}
	assertPayload(t, f.onlyStored(t, f.tenant), []string{"plain-token-value"}, []string{"plain-note-value"})
}

// The registry loses its database while ingest keeps its own: nothing may be
// stored, and the refusal must be one a pusher retries.
func TestRedaction_FailedLookupRefusesAndStoresNothing(t *testing.T) {
	for name, bundled := range map[string]bool{"bundled and tenant": true, "tenant only": false} {
		t.Run(name, func(t *testing.T) {
			f := newUnionFixture(t)
			if bundled {
				f.collide(t, []string{"$.note"}, nil)
			} else {
				registry := f.boot(t, f.app)
				f.register(t, registry, f.tenant, "1.0.0", f.schema("1.0.0", unionProperties, ""))
				f.register(t, registry, f.tenant, "1.1.0", f.schema("1.1.0", unionProperties, rulesKey("$.note")))
			}
			down := dbtest.NewAppPool(t)
			registry := f.boot(t, down)
			down.Close()

			err := f.push(t, ingest.New(f.app, registry), f.tenant)
			if !errors.Is(err, ingest.ErrRegistryUnavailable) {
				t.Fatalf("err = %v, want ErrRegistryUnavailable", err)
			}
			if strings.Contains(err.Error(), "closed") {
				t.Errorf("client error carries the cause: %v", err)
			}
			if got := f.stored(t, f.tenant); len(got) != 0 {
				t.Fatalf("stored despite the failed lookup: %v", got)
			}
			if _, err := redact.Current(context.Background(), registry, f.tenant, f.kind, "1.1.0",
				[]byte(`{"note":"plain-note-value"}`)); err == nil {
				t.Error("read succeeded without the tenant's rules")
			}
		})
	}
}

// ProcessInTx, Check and Redact run while the caller holds a connection, so
// on a one-connection pool the rules must be read on the caller's tx.
func TestRedaction_InsideACallerTxOnAOneConnectionPool(t *testing.T) {
	f := newUnionFixture(t)
	f.collide(t, []string{"$.note"}, nil)

	cfg := f.app.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(one.Close)
	svc := ingest.New(one, f.boot(t, one))

	err = inTenantTx(t, one, f.tenant, true, func(ctx context.Context, tx pgx.Tx) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		checked := f.record(t, samplePayload())
		if err := svc.Check(redact.WithTx(ctx, tx), f.tenant, checked); err != nil {
			return fmt.Errorf("check: %w", err)
		}
		if err := svc.Redact(redact.WithTx(ctx, tx), f.tenant, f.record(t, samplePayload())); err != nil {
			return fmt.Errorf("redact: %w", err)
		}
		_, _, err := svc.ProcessInTx(ctx, tx, f.record(t, samplePayload()),
			credstore.Credential{ID: "test", TenantID: f.tenant}, ingest.LedgerOptions{})
		return err
	})
	if err != nil {
		t.Fatalf("in tx: %v", err)
	}
	assertPayload(t, f.onlyStored(t, f.tenant), []string{"plain-note-value"}, []string{"keep-ref"})
}

// readFails is a registry whose schema read fails at validation.
type readFails struct{ *schemaregistry.Service }

func (readFails) ValidatePayload(context.Context, string, string, string, []byte) error {
	return fmt.Errorf("%w: connection reset", schemaregistry.ErrRegistryReadFailed)
}

func TestRedaction_FailedSchemaReadAtValidationIsRetryable(t *testing.T) {
	f := newUnionFixture(t)
	f.bundle(t, map[string][]byte{"1.1.0": f.schema("1.1.0", unionProperties, "")})

	err := f.push(t, ingest.New(f.app, readFails{f.boot(t, f.app)}), f.tenant)
	if !errors.Is(err, ingest.ErrRegistryUnavailable) || errors.Is(err, ingest.ErrValidation) {
		t.Fatalf("err = %v, want ErrRegistryUnavailable", err)
	}
	if strings.Contains(err.Error(), "connection reset") {
		t.Errorf("client error carries the cause: %v", err)
	}
}
