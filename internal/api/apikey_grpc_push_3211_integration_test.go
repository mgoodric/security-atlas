//go:build integration

// #3211: a key issued or rotated through /v1/admin/credentials authenticates
// on gRPC at once, with the refusals and limits a CLI-issued key has.
//
// Keys are issued after the credstore's boot load unless a test says
// otherwise, so only the apikeystore fallback can know them.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
)

const (
	kind3211      = "sast.scan_result.v1"
	otherKind3211 = "access_review.completion.v1"
	grace3211     = time.Hour
)

// anyPayload3211 registers every kind: the schema registry is not under test.
type anyPayload3211 struct{}

func (anyPayload3211) ValidatePayload(context.Context, string, string, string, []byte) error {
	return nil
}
func (anyPayload3211) IsRegistered(string, string) bool { return true }

type env3211 struct {
	admin, app *pgxpool.Pool
	hasher     *bearer.Hasher
	tenant     string
	keys       *apikeystore.Store
	// ahead is how far the apikeystore's clock runs ahead of the wall clock.
	ahead atomic.Int64
	h     *testHarness
	http  *httptest.Server
}

// newEnv3211 boots a server wired the way cmd/atlas wires it. authPool is the
// apikeystore's lookup pool (nil: the BYPASSRLS pool). preBoot issues keys
// that the credstore's boot load then holds in memory.
func newEnv3211(t *testing.T, authPool *pgxpool.Pool, preBoot func(*env3211)) *env3211 {
	t.Helper()
	return newEnvKeyGrace3211(t, authPool, preBoot, grace3211)
}

// newEnvKeyGrace3211 is newEnv3211 with the apikeystore's rotation grace set
// apart from the server's: cmd/atlas leaves it at the 7-day default (0).
func newEnvKeyGrace3211(t *testing.T, authPool *pgxpool.Pool, preBoot func(*env3211), keyGrace time.Duration) *env3211 {
	t.Helper()
	e := &env3211{admin: dbtest.NewMigratePool(t), app: dbtest.NewAppPool(t)}
	e.tenant = dbtest.SeedTenant(t, e.admin, "evidence_audit_log", "evidence_records", "api_keys", "me_audit_log", "decision_audit_log", "users")
	var err error
	if e.hasher, err = bearer.NewHasher([]byte("test-bearer-hash-key-at-least-32-bytes-long!!")); err != nil {
		t.Fatalf("hasher: %v", err)
	}
	if authPool == nil {
		authPool = e.admin
	}
	e.keys = apikeystore.NewStore(e.app, authPool, e.hasher, keyGrace).
		WithClock(func() time.Time { return time.Now().UTC().Add(time.Duration(e.ahead.Load())) })
	if preBoot != nil {
		preBoot(e)
	}

	srv := api.New(api.Config{RotationGrace: grace3211, IngestService: ingest.New(e.app, anyPayload3211{})})
	srv.AttachDB(e.app)
	srv.AttachAPIKeyStore(e.keys)
	_, adminBearer, err := srv.IssueBootstrapAdminCredential(e.tenant)
	if err != nil {
		t.Fatalf("bootstrap admin: %v", err)
	}
	if _, err := srv.AttachCredstorePersistence(apikeystore.NewPersister(e.app, e.admin, e.hasher)); err != nil {
		t.Fatalf("attach persistence: %v", err)
	}
	liveroletest.Attach(t, srv, e.app)
	jwt := liveroletest.Bearer(t, srv, e.tenant, "admin")

	listener := bufconn.Listen(1 << 20)
	go func() { _ = srv.GRPC.Serve(listener) }()
	t.Cleanup(func() { srv.GRPC.GracefulStop(); _ = listener.Close() })
	e.h = &testHarness{
		srv:         srv,
		dialer:      func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) },
		adminBearer: adminBearer,
		bearer:      jwt,
		tenant:      e.tenant,
	}
	e.http = httptest.NewServer(srv.HTTPHandlerForTests())
	t.Cleanup(e.http.Close)
	return e
}

// adminAPI calls the credentials admin API as a signed-in admin.
func (e *env3211) adminAPI(t *testing.T, path string, body map[string]any, want int) (id, token string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.http.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.h.bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		ID          string `json:"id"`
		BearerToken string `json:"bearer_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != want {
		t.Fatalf("POST %s = %d; want %d", path, resp.StatusCode, want)
	}
	return out.ID, out.BearerToken
}

func (e *env3211) issue(t *testing.T, body map[string]any) (id, token string) {
	t.Helper()
	id, token = e.adminAPI(t, "/v1/admin/credentials", body, http.StatusCreated)
	if token == "" {
		t.Fatal("issue: no bearer_token")
	}
	return id, token
}

// issueCLI issues over gRPC AdminCredentials, the CLI's path.
func (e *env3211) issueCLI(t *testing.T, kinds ...string) string {
	t.Helper()
	stub, done := e.h.adminClient(t)
	defer done()
	resp, err := stub.Issue(bearerCtx(e.h.adminBearer), &adminv1.IssueRequest{
		TenantId: e.tenant, Kinds: kinds, Ttl: durationpb.New(time.Hour),
	})
	if err != nil {
		t.Fatalf("gRPC Issue: %v", err)
	}
	return resp.GetBearerToken()
}

func (e *env3211) push(t *testing.T, token, kind string) (*evidencev1.PushResponse, error) {
	t.Helper()
	stub, done := e.h.evidenceClient(t)
	defer done()
	rec := goodRecord()
	rec.IdempotencyKey = uuid.NewString()
	rec.EvidenceKind = kind
	rec.ObservedAt = timestamppb.Now()
	return stub.Push(bearerCtx(token), &evidencev1.PushRequest{Record: rec})
}

func (e *env3211) requirePush(t *testing.T, want codes.Code, name, token string) {
	t.Helper()
	if _, err := e.push(t, token, kind3211); status.Code(err) != want {
		t.Errorf("%s: push = %v; want %s", name, err, want)
	}
}

func TestGRPCPush3211_AdminIssuedKeyWorksAtOnce(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	_, token := e.issue(t, map[string]any{})
	e.requirePush(t, codes.OK, "admin-issued key", token)
}

func TestGRPCPush3211_Rotation(t *testing.T) {
	var memID, memToken string
	e := newEnv3211(t, nil, func(e *env3211) {
		c, tok, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant, apikeystore.IssueInput{}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("pre-boot issue: %v", err)
		}
		memID, memToken = c.ID, tok
	})
	dbID, dbToken := e.issue(t, map[string]any{})

	for _, pred := range []struct{ name, id, token string }{
		{"boot-loaded", memID, memToken},
		{"issued since boot", dbID, dbToken},
	} {
		e.ahead.Store(0)
		_, succ := e.adminAPI(t, "/v1/admin/credentials/"+pred.id+"/rotate", map[string]any{}, http.StatusOK)
		e.requirePush(t, codes.OK, pred.name+" successor", succ)
		e.requirePush(t, codes.OK, pred.name+" predecessor within grace", pred.token)
		e.ahead.Store(int64(grace3211 + time.Minute))
		e.requirePush(t, codes.Unauthenticated, pred.name+" predecessor past grace", pred.token)
		e.requirePush(t, codes.OK, pred.name+" successor past predecessor grace", succ)
	}
}

func TestGRPCPush3211_RevokedExpiredAndDeactivatedRefused(t *testing.T) {
	e := newEnv3211(t, nil, nil)

	id, revoked := e.issue(t, map[string]any{})
	e.requirePush(t, codes.OK, "before revoke", revoked)
	e.adminAPI(t, "/v1/admin/credentials/"+id+"/revoke", map[string]any{}, http.StatusNoContent)
	e.requirePush(t, codes.Unauthenticated, "revoked", revoked)

	_, expiring := e.issue(t, map[string]any{"ttl_seconds": 60})
	e.requirePush(t, codes.OK, "before expiry", expiring)
	e.ahead.Store(int64(2 * time.Minute))
	e.requirePush(t, codes.Unauthenticated, "expired", expiring)
	e.ahead.Store(0)

	// The admin API mints unowned keys only, so the owner is set directly.
	user := uuid.New()
	if _, err := e.admin.Exec(context.Background(),
		`INSERT INTO users (id, tenant_id, email, display_name, status) VALUES ($1, $2, $3, $3, 'active')`,
		user, e.tenant, "owner-3211@example.com"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, owned, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
		apikeystore.IssueInput{IssuedBy: &user}, apikeystore.Actor{})
	if err != nil {
		t.Fatalf("issue owned key: %v", err)
	}
	e.requirePush(t, codes.OK, "active owner", owned)
	if _, err := e.admin.Exec(context.Background(),
		`UPDATE users SET status = 'disabled', active = false WHERE id = $1`, user); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	e.requirePush(t, codes.Unauthenticated, "deactivated owner", owned)
}

// Calendar-feed and policy-sync keys are refused whether the credstore
// (boot-loaded) or the apikeystore (issued since boot) resolves them.
func TestGRPCPush3211_CalendarAndPolicySyncRefused(t *testing.T) {
	calendar := apikeystore.IssueInput{AllowedKinds: []string{credstore.KindCalendarRead}}
	policy := apikeystore.IssueInput{Purpose: credstore.PurposePolicySync}
	var memCalendar, memPolicy string
	issue := func(e *env3211, in apikeystore.IssueInput) string {
		_, tok, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant, in, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		return tok
	}
	e := newEnv3211(t, nil, func(e *env3211) {
		memCalendar, memPolicy = issue(e, calendar), issue(e, policy)
	})

	e.requirePush(t, codes.Unauthenticated, "boot-loaded calendar key", memCalendar)
	e.requirePush(t, codes.PermissionDenied, "boot-loaded policy-sync key", memPolicy)
	e.requirePush(t, codes.Unauthenticated, "new calendar key", issue(e, calendar))
	e.requirePush(t, codes.PermissionDenied, "new policy-sync key", issue(e, policy))
}

func TestGRPCPush3211_KindLimitsAndTenantMatchCLIKeys(t *testing.T) {
	a := newEnv3211(t, nil, nil)
	b := newEnv3211(t, nil, nil)
	_, uiToken := a.issue(t, map[string]any{"allowed_kinds": []string{kind3211}})
	_, uiTokenB := b.issue(t, map[string]any{"allowed_kinds": []string{kind3211}})

	for _, k := range []struct {
		name, token, tenant string
		env                 *env3211
	}{
		{"admin-API key", uiToken, a.tenant, a},
		{"CLI key", a.issueCLI(t, kind3211), a.tenant, a},
		{"admin-API key, tenant B", uiTokenB, b.tenant, b},
	} {
		if _, err := k.env.push(t, k.token, otherKind3211); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: disallowed kind = %v; want PermissionDenied", k.name, err)
		}
		resp, err := k.env.push(t, k.token, kind3211)
		if err != nil {
			t.Errorf("%s: allowed kind: %v", k.name, err)
			continue
		}
		var got string
		if err := a.admin.QueryRow(context.Background(),
			`SELECT tenant_id::text FROM evidence_records WHERE id = $1`,
			resp.GetReceipt().GetRecordId()).Scan(&got); err != nil {
			t.Fatalf("%s: read ledger row: %v", k.name, err)
		}
		if got != k.tenant {
			t.Errorf("%s: ledger tenant = %s; want %s", k.name, got, k.tenant)
		}
	}
}

func TestGRPCPush3211_LookupFailureRefusedNotReportedInvalid(t *testing.T) {
	dead, err := pgxpool.New(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Skipf("DATABASE_URL required: %v", err)
	}
	dead.Close()
	e := newEnv3211(t, dead, nil)
	_, token := e.issue(t, map[string]any{})

	_, err = e.push(t, token, kind3211)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("push with a dead lookup pool = %v; want Unavailable", err)
	}
	msg := status.Convert(err).Message()
	if strings.Contains(msg, "invalid") || strings.Contains(msg, "pool") {
		t.Errorf("message = %q; want neither an invalid-key claim nor database detail", msg)
	}
}
