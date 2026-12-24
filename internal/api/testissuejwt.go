// Slice 201 — env-gated POST /v1/test/issue-jwt endpoint that mints a
// JWT for the Playwright e2e harness.
//
// This is the runtime analog of `Server.IssueTestJWT(t, claims)` from
// `internal/api/server_testing.go` (slice 197). Where IssueTestJWT is a
// compile-time-gated helper that takes `testing.TB` and is unusable
// from production code, this endpoint is callable from any HTTP client
// — gated AT REQUEST TIME on `ATLAS_TEST_MODE=1`. The Playwright
// global-setup module (`web/e2e/global-setup.ts`) POSTs to this route
// once per test invocation, then seeds the returned JWT into
// `process.env.TEST_BEARER` for downstream specs.
//
// Slice 197 retired the slice 034 opaque-bearer middleware; the
// Playwright fixtures still set `sa_session_token` as a cookie, but the
// Next.js BFF (`web/lib/api/bff.ts`) forwards that cookie value as
// `Authorization: Bearer <value>` to the atlas Go server, where the
// slice 190 jwtmw middleware shape-checks for the `eyJ` JWT prefix.
// So the fixture continues to work as-is — only the VALUE of the
// cookie changes (from a static "test-bearer-e2e" to a freshly minted
// JWT).
//
// P0-201-2 (production safety):
//
//   - The handler refuses with 404 when `ATLAS_TEST_MODE != "1"`. A
//     404 is indistinguishable from "route not mounted" — defense in
//     depth so a misconfigured production binary that somehow keeps
//     the route mounted still returns a uniform Not-Found response.
//   - The route is conditionally mounted in `httpserver.go` ONLY when
//     `ATLAS_TEST_MODE=1` AT BOOT TIME, so the typical production
//     binary never sees the route at all.
//
// P0-201-3: the JWT is minted at request time and lives only in the
// response body. It is never persisted, never logged, never baked into
// an image layer.
//
// P0-201-4: the handler signs through `s.jwtSigner` — the SAME
// `tokensign.Signer` instance the slice 190 middleware verifies
// against, wired by `cmd/atlas/main.go` from the slice 187
// `fsstore.Open` keystore. There is no parallel test-only signing
// surface, no separate test keystore, no weakened constraints.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/testjwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// testModeEnvVar is the environment variable that gates the
// /v1/test/issue-jwt endpoint. Set to "1" by the Playwright CI workflow
// + the local self-host bundle's test-mode profile. Unset (or any value
// other than "1") makes the handler refuse with 404.
const testModeEnvVar = "ATLAS_TEST_MODE"

// issueTestJWTRequest is the JSON body accepted by the handler. All
// fields are optional except TenantID (without a tenant the JWT cannot
// satisfy the slice-190 tenant-scope invariant in jwt.Validate).
//
// Defaults applied when fields are zero:
//
//   - UserID: empty → subject = a deterministic UUIDv5 of the tenant
//     (testSubjectFor). It was "test-admin:<tenant>" until #1850; it is
//     a UUID now so a super_admin token's subject can hold a
//     super_admins row. A caller wanting `/v1/me` to resolve to a real
//     users row supplies the row's UUID here.
//   - Roles: nil → ["admin"]. The jwtmw bridge stamps these onto the
//     synthesized credential's OwnerRoles.
//   - SuperAdmin: defaults true. The jwtmw bridge maps SuperAdmin into
//     both IsAdmin AND IsApprover on the credential — the typical
//     Playwright spec needs admin-gated routes (settings, dashboards,
//     admin-bootstrap). #1850: the JWT middleware re-reads super_admins
//     and drops a claim the table does not back, so a super_admin mint
//     also records the subject in super_admins (grantTestSuperAdmin).
//     This is the test-mode analogue of the production mint, which sets
//     the claim FROM that table.
//
// Slice 389 — multi-tenant extension (JUDGMENT, see
// docs/audit-log/389-multi-tenant-jwt-rls-leak-spec-decisions.md):
//
//   - AvailableTenants: optional. When omitted/empty the minted JWT is
//     single-tenant (`atlas:available_tenants[] = [TenantID]`), exactly
//     as slice 201 shipped — strictly backward compatible. When
//     supplied, the minted JWT carries that set verbatim, enabling the
//     RFC 8693 token-exchange tenant-switch flow (slice 188/192) and
//     the multi-tenant `<TenantSwitcher>` chrome (slice 192). TenantID
//     MUST appear in the set (the current tenant is always a member of
//     available tenants — enforced by jwt.Validate's tenant-scope
//     invariant); the handler rejects a violation with 400 rather than
//     mint a token jwt.Validate would later refuse.
//   - RolesByTenant: optional. Per-tenant role lists for the
//     multi-tenant case. Keyed by tenant UUID string. When supplied it
//     is the authoritative role map; the top-level Roles field then
//     applies only as the fallback for any tenant absent from the map.
//     When omitted, every tenant in the set inherits the (possibly
//     defaulted) top-level Roles list.
//
// This extension does NOT widen the production attack surface: the
// endpoint is still gated by ATLAS_TEST_MODE at both mount time
// (httpserver.go) and request time (below), and still signs through the
// single `s.jwtSigner` (P0-201-4). A production binary never mounts the
// route; a misconfigured one still 404s per-request.
type issueTestJWTRequest struct {
	TenantID         string              `json:"tenant_id"`
	UserID           string              `json:"user_id,omitempty"`
	Roles            []string            `json:"roles,omitempty"`
	SuperAdmin       *bool               `json:"super_admin,omitempty"`
	AvailableTenants []string            `json:"available_tenants,omitempty"`
	RolesByTenant    map[string][]string `json:"roles_by_tenant,omitempty"`
	// WebSignIn marks the token as a web-app sign-in (#3230).
	WebSignIn bool `json:"web_sign_in,omitempty"`
}

// issueTestJWTResponse is the JSON body returned on success. The
// Playwright global-setup module reads `token` and writes it into
// `process.env.TEST_BEARER`.
type issueTestJWTResponse struct {
	Token string `json:"token"`
}

// handleIssueTestJWT serves POST /v1/test/issue-jwt. See the package
// comment block at the top of this file for the full design rationale.
//
// Failure modes:
//
//   - 404 — ATLAS_TEST_MODE != "1" (production-safe default).
//   - 404 — s.jwtSigner == nil (no OAuth keystore wired; the route is
//     effectively absent).
//   - 400 — invalid JSON body OR missing/invalid tenant_id.
//   - 500 — signing failure (e.g., keystore inaccessible mid-request).
func (s *Server) handleIssueTestJWT(w http.ResponseWriter, r *http.Request) {
	// P0-201-2: per-request env-gate check. Belt-and-suspenders on top
	// of the mount-time gate in httpserver.go — a hypothetical bug that
	// leaves the route mounted in production still returns 404 here.
	if os.Getenv(testModeEnvVar) != "1" {
		http.NotFound(w, r)
		return
	}
	if s.jwtSigner == nil {
		// No keystore wired → behave as if the route were absent.
		http.NotFound(w, r)
		return
	}

	var body issueTestJWTRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"invalid JSON body"}`, http.StatusBadRequest)
		return
	}
	tenant, err := uuid.Parse(body.TenantID)
	if err != nil {
		http.Error(w, `{"error":"tenant_id must be a UUID"}`, http.StatusBadRequest)
		return
	}

	// Apply defaults.
	subject := body.UserID
	if subject == "" {
		subject = testSubjectFor(tenant).String()
	}
	roles := body.Roles
	if roles == nil {
		roles = []string{"admin"}
	}
	superAdmin := true
	if body.SuperAdmin != nil {
		superAdmin = *body.SuperAdmin
	}

	// Slice 389 — resolve the available-tenants set + per-tenant role
	// map. When `available_tenants` is omitted the JWT stays
	// single-tenant (the slice 201 shape, byte-identical). When
	// supplied the JWT spans the given set; the current tenant MUST be
	// a member (jwt.Validate's tenant-scope invariant) — we reject a
	// violation up front rather than mint a token the validator refuses.
	available := []uuid.UUID{tenant}
	rolesByTenant := map[uuid.UUID][]string{tenant: roles}
	if len(body.AvailableTenants) > 0 {
		parsed := make([]uuid.UUID, 0, len(body.AvailableTenants))
		roleMap := make(map[uuid.UUID][]string, len(body.AvailableTenants))
		seenCurrent := false
		for _, raw := range body.AvailableTenants {
			id, perr := uuid.Parse(raw)
			if perr != nil {
				http.Error(w, `{"error":"available_tenants entries must be UUIDs"}`, http.StatusBadRequest)
				return
			}
			if id == tenant {
				seenCurrent = true
			}
			parsed = append(parsed, id)
			// Per-tenant roles: prefer the explicit map entry, else the
			// (possibly defaulted) top-level Roles list.
			if perTenant, ok := body.RolesByTenant[raw]; ok && perTenant != nil {
				roleMap[id] = perTenant
			} else {
				roleMap[id] = roles
			}
		}
		if !seenCurrent {
			http.Error(w, `{"error":"tenant_id must be a member of available_tenants"}`, http.StatusBadRequest)
			return
		}
		available = parsed
		rolesByTenant = roleMap
	}

	// Build claims. The shape mirrors testjwt.AdminFor / OwnerFor —
	// the per-tenant role list goes under Roles[tenant], the SuperAdmin
	// flag drives IsAdmin + IsApprover at jwtmw bridge time, and the
	// Subject carries through to cred.UserID (which /v1/me parses as a
	// UUID to resolve the real users row).
	now := time.Now().UTC()
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   subject,
			Issuer:    s.jwtIssuer,
			Audience:  []string{s.jwtAudience},
			IssuedAt:  now.Unix(),
			ExpiresAt: now.Add(testjwt.DefaultExpiry).Unix(),
		},
		CurrentTenantID:  tenant,
		AvailableTenants: available,
		Roles:            rolesByTenant,
		SuperAdmin:       superAdmin,
		WebSignIn:        body.WebSignIn,
	}

	// A subject whose password was changed or reset has a session version
	// (#3285); a token without it would be refused.
	if id, err := uuid.Parse(jwtmw.SubjectUserID(subject)); err == nil && s.jwtRevoked != nil {
		if claims.SessionVersion, err = s.jwtRevoked.SessionVersion(r.Context(), id); err != nil {
			http.Error(w, `{"error":"session version read failure"}`, http.StatusInternalServerError)
			return
		}
	}

	if superAdmin {
		if err := s.grantTestSuperAdmin(r.Context(), tenant, subject); err != nil {
			http.Error(w, `{"error":"super_admin grant failure"}`, http.StatusInternalServerError)
			return
		}
	}

	token, err := s.jwtSigner.Sign(r.Context(), claims)
	if err != nil {
		http.Error(w, `{"error":"sign failure"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(issueTestJWTResponse{Token: token})
}

// testModeEnabled reports whether the env-gate is set. Used by
// httpserver.go to decide whether to mount the /v1/test/issue-jwt
// route at boot time.
// testSubjectNamespace scopes the UUIDv5 default subjects minted by
// handleIssueTestJWT. Arbitrary but fixed, so a tenant always maps to
// the same test subject across runs.
var testSubjectNamespace = uuid.MustParse("6a1c1850-7e57-4a7d-9c0e-5e5ca1ab0001")

// testSubjectFor is the default test-token subject for tenant: a
// deterministic UUIDv5, so it can be recorded in super_admins.
func testSubjectFor(tenant uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(testSubjectNamespace, tenant[:])
}

// grantTestSuperAdmin records subject in super_admins so the JWT
// middleware's live re-check (#1850) backs the super_admin claim this
// endpoint is about to mint. A grant counts only on a users row, so it
// creates one in tenant when the subject has none; an existing row is left as
// it is. Reached only from handleIssueTestJWT, after its ATLAS_TEST_MODE
// gate. A subject that is not a UUID cannot hold a row and is refused; with no
// DB wired (unit servers) there is nothing to re-check against, so the grant
// is skipped.
func (s *Server) grantTestSuperAdmin(ctx context.Context, tenant uuid.UUID, subject string) error {
	if os.Getenv(testModeEnvVar) != "1" {
		return errors.New("test mode is off")
	}
	userID, err := uuid.Parse(strings.TrimPrefix(subject, "user:"))
	if err != nil {
		return fmt.Errorf("super_admin test subject must be a UUID: %w", err)
	}
	pool := s.authPool
	if pool == nil {
		pool = s.dbPool
	}
	if pool == nil {
		return nil
	}
	tctx, err := tenancy.WithTenant(ctx, tenant.String())
	if err != nil {
		return err
	}
	tx, err := pool.Begin(tctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(tctx) }()
	if err := tenancy.ApplyTenant(tctx, tx); err != nil {
		return err
	}
	// The e2e fixtures replace a row under this email domain with their own.
	if _, err := tx.Exec(tctx,
		`INSERT INTO users (id, tenant_id, email, display_name, status)
		 VALUES ($1, $2, $3, 'Test super admin', 'active')
		 ON CONFLICT (id) DO NOTHING`,
		userID, tenant, userID.String()+"@test-issuer.invalid",
	); err != nil {
		return fmt.Errorf("test super_admin account: %w", err)
	}
	if _, err := tx.Exec(tctx,
		`INSERT INTO super_admins (user_id, granted_via) VALUES ($1, 'manual_grant')
		 ON CONFLICT (user_id) DO NOTHING`,
		userID,
	); err != nil {
		return err
	}
	return tx.Commit(tctx)
}

func testModeEnabled() bool {
	return os.Getenv(testModeEnvVar) == "1"
}
