//go:build integration

// #3375: the way back in that the docs, /login and the first-install card
// name. A locked-out admin runs the atlas-cli binary itself, on the
// migrate role, and signs in through the production router with the issuer
// set.
package localpassword_test

import (
	"encoding/json"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/authz"
)

func TestLockedOutAdminRecoversWithAtlasCLI(t *testing.T) {
	s, tenant := newStack(t), seedTenant(t)
	p := member(t, tenant, authz.RoleAdmin)
	if got := s.login(p, newPass); got != http.StatusUnauthorized {
		t.Fatalf("login before the reset = %d, want 401", got)
	}

	bin := filepath.Join(t.TempDir(), "atlas-cli")
	build := osexec.Command("go", "build", "-o", bin, "github.com/mgoodric/security-atlas/cmd/atlas-cli")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build atlas-cli: %v\n%s", err, out)
	}
	cmd := osexec.Command(bin, "users", "reset-password", "--email", p.email, "--tenant-id", tenant.String())
	cmd.Env = append(os.Environ(), "DATABASE_URL="+os.Getenv("DATABASE_URL"))
	cmd.Stdin = strings.NewReader(newPass + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("users reset-password: %v\n%s", err, out)
	}

	rr := s.do("", http.MethodPost, "/auth/local/login",
		map[string]string{"tenant_id": tenant.String(), "email": p.email, "password": newPass})
	expect(t, "login after the reset", rr, http.StatusOK)
	var body struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Token == "" {
		t.Fatalf("login token = %q, %v", body.Token, err)
	}
	if got := s.me(body.Token); got != http.StatusOK {
		t.Fatalf("/v1/me with the new session = %d, want 200", got)
	}
}
