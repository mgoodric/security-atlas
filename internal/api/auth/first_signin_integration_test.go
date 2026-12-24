//go:build integration

// Which web sign-ins end the first-install state, against real Postgres with
// the server wired as cmd/atlas wires it.
package auth_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/platform"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type firstInstall struct {
	harness
	srv       *api.Server
	status    *platform.Status
	tokenPath string
}

// newFirstInstall is an install nobody has signed in to: the marker unset and
// the token file on disk.
func newFirstInstall(t *testing.T) firstInstall {
	t.Helper()
	h := newHarness(t)
	f := firstInstall{harness: h, status: platform.NewStatus(h.app, h.admin)}
	f.tokenPath = filepath.Join(t.TempDir(), platform.BootstrapTokenFile)
	if err := platform.WriteBootstrapToken(f.tokenPath, "sample-token-value"); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	f.srv = f.server(t, f.status)
	return f
}

func (f firstInstall) server(t *testing.T, status *platform.Status) *api.Server {
	t.Helper()
	srv := api.New(api.Config{})
	liveroletest.Attach(t, srv, f.app)
	srv.AttachPlatformStatus(status)
	srv.AttachBootstrapTokenPath(f.tokenPath)
	srv.AttachLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return srv
}

// wire attaches handler to the server, which is what installs the hook.
func wire(srv *api.Server, handler *authapi.Handler) *authapi.Handler {
	srv.AttachAuthHandler(handler)
	return handler
}

// localUser creates a password user holding role (none when empty).
func (f firstInstall) localUser(t *testing.T, tenantID uuid.UUID, email, role string) uuid.UUID {
	t.Helper()
	ctx, err := tenancy.WithTenant(context.Background(), tenantID.String())
	if err != nil {
		t.Fatalf("tenant ctx: %v", err)
	}
	u, err := users.NewStore(f.app).CreateLocal(ctx, users.CreateLocalInput{
		TenantID: tenantID, Email: email, DisplayName: "Sample", Password: loginPassword,
	})
	if err != nil {
		t.Fatalf("CreateLocal: %v", err)
	}
	if role != "" {
		f.grant(t, tenantID, u.ID, role)
	}
	return u.ID
}

func (f firstInstall) grant(t *testing.T, tenantID, userID uuid.UUID, role string) {
	t.Helper()
	if _, err := f.admin.Exec(context.Background(),
		`INSERT INTO user_roles (tenant_id, user_id, role) VALUES ($1, $2, $3)`,
		tenantID, userID.String(), role); err != nil {
		t.Fatalf("grant: %v", err)
	}
}

func (f firstInstall) login(t *testing.T, srv *api.Server, tenantID uuid.UUID, email, pw string, want int) {
	t.Helper()
	handler := wire(srv, f.localLoginHandler())
	rec := postLogin(handler, `{"tenant_id":"`+tenantID.String()+`","email":"`+email+`","password":"`+pw+`"}`)
	if rec.Code != want {
		t.Fatalf("login = %d, want %d; body %s", rec.Code, want, rec.Body.String())
	}
}

func (f firstInstall) assertState(t *testing.T, ended bool) {
	t.Helper()
	first, err := f.status.IsFirstInstall(context.Background())
	if err != nil {
		t.Fatalf("IsFirstInstall: %v", err)
	}
	_, statErr := os.Stat(f.tokenPath)
	if first == ended || os.IsNotExist(statErr) != ended {
		t.Fatalf("first_install=%t token file err=%v; want ended=%t", first, statErr, ended)
	}
}

func twoTenants(t *testing.T, f firstInstall) (boot, other uuid.UUID) {
	t.Helper()
	boot, other = uuid.New(), uuid.New()
	f.insertTenant(t, boot, "Boot Org", "boot-org", true)
	f.insertTenant(t, other, "Other Org", "other-org", false)
	return boot, other
}

func TestFirstSignin_PasswordAdminEndsIt(t *testing.T) {
	f := newFirstInstall(t)
	boot, _ := twoTenants(t, f)
	f.localUser(t, boot, "admin@example.test", "admin")

	f.login(t, f.srv, boot, "admin@example.test", loginPassword, http.StatusOK)
	f.assertState(t, true)

	// A second start must still see it without any session to go by.
	if _, err := f.admin.Exec(context.Background(), `DELETE FROM sessions`); err != nil {
		t.Fatal(err)
	}
	signedIn, err := f.status.AnyoneSignedIn(context.Background())
	if err != nil || !signedIn {
		t.Fatalf("AnyoneSignedIn = %t, %v; want true", signedIn, err)
	}
}

func TestFirstSignin_OtherSignInsChangeNothing(t *testing.T) {
	f := newFirstInstall(t)
	boot, other := twoTenants(t, f)
	f.localUser(t, boot, "admin@example.test", "admin")
	f.localUser(t, boot, "viewer@example.test", "viewer")
	f.localUser(t, boot, "norole@example.test", "")
	f.localUser(t, other, "elsewhere@example.test", "admin")

	f.login(t, f.srv, boot, "viewer@example.test", loginPassword, http.StatusOK)
	f.login(t, f.srv, boot, "norole@example.test", loginPassword, http.StatusOK)
	f.login(t, f.srv, other, "elsewhere@example.test", loginPassword, http.StatusOK)
	f.login(t, f.srv, boot, "admin@example.test", "wrong password here", http.StatusUnauthorized)
	f.assertState(t, false)
}

func TestFirstSignin_SuperAdminEndsIt(t *testing.T) {
	f := newFirstInstall(t)
	_, other := twoTenants(t, f)
	id := f.localUser(t, other, "root@example.test", "")
	if _, err := f.admin.Exec(context.Background(),
		`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'bootstrap_first_install')`, id); err != nil {
		t.Fatalf("super admin: %v", err)
	}

	f.login(t, f.srv, other, "root@example.test", loginPassword, http.StatusOK)
	f.assertState(t, true)
}

func TestFirstSignin_FailureDoesNotStopSignInAndIsRetried(t *testing.T) {
	f := newFirstInstall(t)
	boot, _ := twoTenants(t, f)
	f.localUser(t, boot, "admin@example.test", "admin")

	broken, err := pgxpool.New(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	broken.Close()

	f.login(t, f.server(t, platform.NewStatus(f.app, broken)), boot, "admin@example.test", loginPassword, http.StatusOK)
	f.assertState(t, false)

	f.login(t, f.srv, boot, "admin@example.test", loginPassword, http.StatusOK)
	f.assertState(t, true)
}

func TestFirstSignin_SSOFirstAdminEndsIt(t *testing.T) {
	f := newFirstInstall(t)
	seeded := uuid.New()
	f.insertTenant(t, seeded, "Seeded Org", "seeded-org", true)
	idp := newFakeIdP(t)
	f.hookOIDC = func(h *authapi.Handler) { wire(f.srv, h) }

	rec := f.callbackVia(t, idp, seeded)
	if rec.Code != http.StatusFound {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body.String())
	}
	f.assertState(t, true)
}

func TestFirstSignin_InvitedFirstAdminEndsIt(t *testing.T) {
	f := newFirstInstall(t)
	boot, _ := twoTenants(t, f)
	sender := f.localUser(t, boot, "sender@example.test", "admin")

	hasher, err := bearer.NewHasher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	store := invites.NewStore(f.app, hasher)
	_, token, err := store.Create(context.Background(), boot,
		invites.Actor{UserID: sender, Principal: "user:" + sender.String(), SignedIn: true},
		invites.NewInput{Email: "invited@example.test", DisplayName: "Invited", Role: "admin"})
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	handler := wire(f.srv, authapi.New(oidc.New(stubResolver{}, testStateKey, loopbackIdP),
		users.NewStoreWithAuthPool(f.app, f.admin), sessions.NewStore(f.app, time.Hour), false, nil))
	handler.AttachInvites(store)

	rec := httptest.NewRecorder()
	handler.AcceptInvite(rec, httptest.NewRequest(http.MethodPost, "/auth/local/invite",
		strings.NewReader(`{"token":"`+token+`","password":"`+loginPassword+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	f.assertState(t, true)
}

func TestFirstSignin_TwoAtOnce(t *testing.T) {
	f := newFirstInstall(t)
	boot, _ := twoTenants(t, f)
	f.localUser(t, boot, "admin@example.test", "admin")
	handler := wire(f.srv, f.localLoginHandler())
	body := `{"tenant_id":"` + boot.String() + `","email":"admin@example.test","password":"` + loginPassword + `"}`

	start := make(chan struct{})
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			codes <- postLogin(handler, body).Code
		}()
	}
	close(start)
	for range 2 {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("login = %d, want 200", code)
		}
	}
	f.assertState(t, true)
}

func TestFirstSignin_RemovedAdminRoleChangesNothing(t *testing.T) {
	f := newFirstInstall(t)
	boot, _ := twoTenants(t, f)
	id := f.localUser(t, boot, "former@example.test", "admin")
	if _, err := f.admin.Exec(context.Background(),
		`DELETE FROM user_roles WHERE tenant_id = $1 AND user_id = $2 AND role = 'admin'`,
		boot, id.String()); err != nil {
		t.Fatalf("remove role: %v", err)
	}

	f.login(t, f.srv, boot, "former@example.test", loginPassword, http.StatusOK)
	f.assertState(t, false)
}
