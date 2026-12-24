//go:build integration

// #3245: the gRPC admin service sees keys issued, rotated and revoked through
// /v1/admin/credentials without a restart, and the gRPC key lookup is bounded.
//
// Shares the harness in apikey_grpc_push_3211_integration_test.go.
package api_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func (e *env3211) listed(t *testing.T) map[string]int {
	t.Helper()
	stub, done := e.h.adminClient(t)
	defer done()
	resp, err := stub.List(bearerCtx(e.h.adminBearer), &adminv1.ListRequest{})
	if err != nil {
		t.Fatalf("gRPC List: %v", err)
	}
	ids := map[string]int{}
	for _, h := range resp.GetHandles() {
		ids[h.GetId()]++
	}
	return ids
}

func (e *env3211) rotate(t *testing.T, id string) (*adminv1.RotateResponse, error) {
	t.Helper()
	stub, done := e.h.adminClient(t)
	defer done()
	return stub.Rotate(bearerCtx(e.h.adminBearer), &adminv1.RotateRequest{Id: id})
}

func (e *env3211) revoke(t *testing.T, id string) error {
	t.Helper()
	stub, done := e.h.adminClient(t)
	defer done()
	_, err := stub.Revoke(bearerCtx(e.h.adminBearer), &adminv1.RevokeRequest{Id: id})
	return err
}

// auditRows counts the tenant's rows of action that name principal.
func (e *env3211) auditRows(t *testing.T, action, principal string) (n int) {
	t.Helper()
	if err := e.admin.QueryRow(context.Background(),
		`SELECT count(*) FROM me_audit_log WHERE tenant_id = $1 AND action = $2 AND actor_principal = $3`,
		e.tenant, action, principal).Scan(&n); err != nil {
		t.Fatalf("count %s rows: %v", action, err)
	}
	return n
}

func TestGRPCAdmin3245_UIKeyListedRotatedRevoked(t *testing.T) {
	// cmd/atlas builds the apikeystore with the 7-day default grace; gRPC
	// Rotate must keep the server's.
	e := newEnvKeyGrace3211(t, nil, nil, 0)
	// Before any issue, the only key is the caller's own.
	var caller string
	for k := range e.listed(t) {
		caller = k
	}
	cliToken := e.issueCLI(t)
	id, token := e.issue(t, map[string]any{})

	before := e.listed(t)
	if before[id] != 1 {
		t.Fatalf("gRPC List names the UI key %d times; want once", before[id])
	}
	// The bootstrap key is memory-only and the CLI key has a row: both once.
	if len(before) != 3 {
		t.Fatalf("gRPC List = %v; want the bootstrap, CLI and UI keys", before)
	}
	for k, n := range before {
		if n != 1 {
			t.Errorf("gRPC List names %s %d times; want once", k, n)
		}
	}

	rotations := e.auditRows(t, apikeystore.AuditActionKeyRotate, caller)
	resp, err := e.rotate(t, id)
	if err != nil {
		t.Fatalf("gRPC Rotate of a UI key: %v", err)
	}
	if got := time.Until(resp.GetPredecessorExpiresAt().AsTime()); got < grace3211-time.Minute || got > grace3211+time.Minute {
		t.Errorf("predecessor expires in %s; want the server grace %s", got, grace3211)
	}
	if got := e.auditRows(t, apikeystore.AuditActionKeyRotate, caller); got != rotations+1 {
		t.Errorf("rotate audit rows = %d; want %d", got, rotations+1)
	}
	successor := resp.GetHandle().GetId()
	e.requirePush(t, codes.OK, "successor", resp.GetBearerToken())
	e.requirePush(t, codes.OK, "predecessor within grace", token)
	e.requirePush(t, codes.OK, "CLI key", cliToken)

	revocations := e.auditRows(t, apikeystore.AuditActionKeyRevoke, caller)
	for _, k := range []string{id, successor} {
		if err := e.revoke(t, k); err != nil {
			t.Fatalf("gRPC Revoke %s: %v", k, err)
		}
	}
	if got := e.auditRows(t, apikeystore.AuditActionKeyRevoke, caller); got != revocations+2 {
		t.Errorf("revoke audit rows = %d; want %d", got, revocations+2)
	}
	e.requirePush(t, codes.Unauthenticated, "revoked predecessor", token)
	e.requirePush(t, codes.Unauthenticated, "revoked successor", resp.GetBearerToken())
	after := e.listed(t)
	if after[id] != 0 || after[successor] != 0 {
		t.Errorf("gRPC List still names revoked keys: %v", after)
	}
	for _, unknown := range []string{"key_nope", "nope", "key_00000000-0000-0000-0000-000000000001"} {
		if err := e.revoke(t, unknown); status.Code(err) != codes.NotFound {
			t.Errorf("Revoke(%s) = %v; want NotFound", unknown, err)
		}
	}
}

// A boot-loaded key revoked in the UI is still active in the credstore's
// memory: Rotate must not mint a successor to it, nor List name it.
func TestGRPCAdmin3245_UIRevocationOfBootLoadedKeySeen(t *testing.T) {
	var id string
	e := newEnv3211(t, nil, func(e *env3211) {
		c, _, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant, apikeystore.IssueInput{}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("pre-boot issue: %v", err)
		}
		id = c.ID
	})
	if n := e.listed(t)[id]; n != 1 {
		t.Fatalf("boot-loaded key listed %d times; want once", n)
	}
	e.adminAPI(t, "/v1/admin/credentials/"+id+"/revoke", map[string]any{}, 204)

	if n := e.listed(t)[id]; n != 0 {
		t.Errorf("revoked boot-loaded key still listed %d times", n)
	}
	if _, err := e.rotate(t, id); status.Code(err) != codes.NotFound {
		t.Fatalf("Rotate of a UI-revoked key = %v; want NotFound", err)
	}
}

func TestGRPCAdmin3245_OtherTenantsKeyNotFound(t *testing.T) {
	a := newEnv3211(t, nil, nil)
	b := newEnv3211(t, nil, nil)
	id, token := a.issue(t, map[string]any{})

	if n := b.listed(t)[id]; n != 0 {
		t.Errorf("tenant B lists tenant A's key")
	}
	if _, err := b.rotate(t, id); status.Code(err) != codes.NotFound {
		t.Errorf("tenant B Rotate = %v; want NotFound", err)
	}
	if err := b.revoke(t, id); status.Code(err) != codes.NotFound {
		t.Errorf("tenant B Revoke = %v; want NotFound", err)
	}
	a.requirePush(t, codes.OK, "tenant A key", token)
}

// A lookup that cannot get a database connection is given up after 2s and is
// retryable. The held connection is in this test's own pool.
func TestGRPCAdmin3245_UnknownTokenLookupBounded(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Skipf("DATABASE_URL required: %v", err)
	}
	cfg.MaxConns = 1
	auth, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(auth.Close)
	e := newEnv3211(t, auth, nil)
	_, token := e.issue(t, map[string]any{})

	conn, err := auth.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()

	// A caller with no deadline of its own, so only the server's applies. The
	// timer stops a regression hanging the test.
	stub, done := e.h.evidenceClient(t)
	defer done()
	ctx, cancel := context.WithCancel(bearerCtx(token))
	defer cancel()
	defer time.AfterFunc(10*time.Second, cancel).Stop()
	start := time.Now()
	_, err = stub.Push(ctx, pushRequest3245())
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("push with a stuck lookup = %v; want Unavailable", err)
	}
	if took := time.Since(start); took < 1500*time.Millisecond || took > 6*time.Second {
		t.Errorf("lookup gave up after %s; want about 2s", took)
	}
}

func pushRequest3245() *evidencev1.PushRequest {
	rec := goodRecord()
	rec.EvidenceKind = kind3211
	return &evidencev1.PushRequest{Record: rec}
}

func (e *env3211) ownedKey(t *testing.T, user uuid.UUID, in apikeystore.IssueInput) (id, token string) {
	t.Helper()
	in.IssuedBy = &user
	c, tok, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant, in, apikeystore.Actor{})
	if err != nil {
		t.Fatalf("issue owned key: %v", err)
	}
	return c.ID, tok
}

func (e *env3211) seedUser(t *testing.T) uuid.UUID {
	t.Helper()
	user := uuid.New()
	if _, err := e.admin.Exec(context.Background(),
		`INSERT INTO users (id, tenant_id, email, display_name, status) VALUES ($1, $2, $3, $3, 'active')`,
		user, e.tenant, user.String()+"@example.com"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return user
}

// untouched fails if id was given a retirement deadline or a successor.
func (e *env3211) untouched(t *testing.T, id string) {
	t.Helper()
	var retired bool
	var successors int
	if err := e.admin.QueryRow(context.Background(),
		`SELECT retires_at IS NOT NULL, (SELECT count(*) FROM api_keys s WHERE s.rotated_from = k.id)
		 FROM api_keys k WHERE k.id = $1`, strings.TrimPrefix(id, "key_")).Scan(&retired, &successors); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	if retired || successors != 0 {
		t.Errorf("refused rotate of %s changed it: retired=%v successors=%d", id, retired, successors)
	}
}

// A rotate hands the caller the successor's plaintext, so another user's key
// is not rotated: the caller could act as that user. Revoking it stays open.
func TestGRPCAdmin3245_RotateRefusesAnotherUsersKey(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	user := liveroletest.Seed(t, e.tenant, "grc_engineer")
	id, token := e.ownedKey(t, user, apikeystore.IssueInput{})

	if _, err := e.rotate(t, id); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("Rotate of another user's key = %v; want PermissionDenied", err)
	}
	e.untouched(t, id)
	e.requirePush(t, codes.OK, "owned key after refused rotate", token)

	// Nor may another user, though an admin (#3336).
	_, otherAdmin := e.ownedKey(t, e.seedUser(t), apikeystore.IssueInput{IsAdmin: true})
	other, closeOther := e.h.adminClient(t)
	defer closeOther()
	if _, err := other.Rotate(bearerCtx(otherAdmin), &adminv1.RotateRequest{Id: id}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another user's Rotate of the key = %v; want PermissionDenied", err)
	}
	e.untouched(t, id)

	// The owner's own admin key may rotate it.
	_, ownerAdmin := e.ownedKey(t, user, apikeystore.IssueInput{IsAdmin: true})
	stub, done := e.h.adminClient(t)
	defer done()
	if _, err := stub.Rotate(bearerCtx(ownerAdmin), &adminv1.RotateRequest{Id: id}); err != nil {
		t.Fatalf("owner's Rotate of their own key: %v", err)
	}

	if err := e.revoke(t, id); err != nil {
		t.Fatalf("Revoke of another user's key: %v", err)
	}
	e.requirePush(t, codes.Unauthenticated, "revoked owned key", token)
}

// The calendar feed reads only the credstore's memory, which a rotate through
// api_keys does not reach, so the successor would not open the feed.
func TestGRPCAdmin3245_RotateRefusesCalendarToken(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	for _, kinds := range [][]string{
		{credstore.KindCalendarRead},
		{credstore.KindCalendarRead, kind3211},
	} {
		c, _, err := e.keys.Issue(dbtest.WithTenantCtx(t, e.tenant), e.tenant,
			apikeystore.IssueInput{AllowedKinds: kinds}, apikeystore.Actor{})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		_, err = e.rotate(t, c.ID)
		const want = "a calendar feed token cannot be rotated; revoke it and subscribe to the calendar again"
		if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != want {
			t.Fatalf("Rotate of kinds %v = %v; want FailedPrecondition %q", kinds, err, want)
		}
		e.untouched(t, c.ID)
		if err := e.revoke(t, c.ID); err != nil {
			t.Fatalf("Revoke of a calendar token: %v", err)
		}
	}
}

// Another user's calendar token is refused as another user's key, before the
// calendar refusal, as on HTTP.
func TestGRPCAdmin3245_RotateRefusesAnotherUsersCalendarToken(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	id, _ := e.ownedKey(t, e.seedUser(t), apikeystore.IssueInput{AllowedKinds: []string{credstore.KindCalendarRead}})

	if _, err := e.rotate(t, id); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("Rotate of another user's calendar token = %v; want PermissionDenied", err)
	}
	e.untouched(t, id)
}
