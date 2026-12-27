// Package auth wires the user-facing auth routes:
//
//	GET   /auth/oidc/login    — initiate OIDC code+PKCE flow
//	GET   /auth/oidc/callback — exchange code, upsert user, set session cookie
//	POST  /auth/local/login   — local user/password login (solo deployments)
//	POST  /auth/local/invite  — accept a local invite (invite.go, #3225)
//	POST  /auth/local/reset   — use a password reset link (reset.go, #3226)
//	POST  /auth/logout        — revoke session + clear cookie
//
// The handlers compose the slice-034 packages: oidc.Authenticator drives
// the IdP flow, users.Store provisions/verifies, sessions.Store persists
// the opaque cookie-id session row.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/httperr"
	oauthapi "github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/ratekey"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// LocalASConfig wires the in-app authorization server for /auth/local/login.
// When passed (non-nil) to New, a successful credential verification mints
// an atlas_jwt and includes it in the response body. When nil, LocalLogin
// falls back to pre-slice-209 behavior (atlas_session cookie only) — the
// shape unit-test harnesses that don't wire OAuth depend on.
type LocalASConfig struct {
	Signer   *tokensign.Signer
	Resolver oauthapi.UserResolver
	// Issuer is also used as the audience claim, matching the
	// AttachJWTValidator(signer, revoked, issuer, issuer) convention
	// in cmd/atlas/main.go (audience-equals-issuer for atlas-issued tokens).
	Issuer string
}

// OIDCGroupDeriver is the slice-509 group-to-role resolver surface the OIDC
// callback REUSES to reconcile a user's group-derived roles on login (slice 733
// AC-1). Satisfied by an adapter over *grouprole.Resolver. Injected as an
// interface so this package carries no grouprole import (no cycle) and never
// re-implements derivation logic (P0-733-1). nil = derivation disabled
// (pre-733 behavior); the login still succeeds.
type OIDCGroupDeriver interface {
	// DeriveOnLogin reconciles the user's origin='group-derived' roles from the
	// VALIDATED OIDC groups claim. ctx MUST carry the tenant RLS context. Only
	// validated claims reach here (P0-733-2): the OIDC callback calls this
	// strictly AFTER ID-token signature + issuer + audience + nonce
	// verification. idpConfigID scopes the mapping lookup (509 AC-6). The
	// resolver's last-admin guard + manual-role preservation + fail-closed hold
	// unchanged (AC-4).
	DeriveOnLogin(ctx context.Context, idpConfigID uuid.UUID, userID string, groups []string) error
}

// Handler bundles the auth routes' dependencies.
type Handler struct {
	oidc          *oidc.Authenticator
	users         *users.Store
	sessions      *sessions.Store
	secureCookies bool

	localAS *LocalASConfig

	// groupDeriver, when set, reconciles group-derived roles on OIDC login
	// (slice 733 AC-1). nil leaves the pre-733 behavior (no derivation).
	groupDeriver OIDCGroupDeriver

	// implicitTenant, when set, supplies the tenant for a local login that
	// omits tenant_id (#1727). nil keeps tenant_id required.
	implicitTenant ImplicitTenantResolver

	// ssoConfigured, when set, reports whether any tenant has saved SSO
	// settings; see SSOAvailable.
	ssoConfigured func(context.Context) (bool, error)

	// onSignIn, when set, runs after a web sign-in has its session.
	onSignIn SignInHook

	// loginThrottle rate-limits /auth/local/login per IP and per account
	// before the argon2id work (#1913).
	loginThrottle *loginThrottle

	// invites and inviteLimit serve AcceptInvite; nil until AttachInvites.
	invites     *invites.Store
	inviteLimit *ratelimit.Limiter

	// resets and resetLimit serve ResetPassword; nil until AttachPasswordReset.
	resets     *localpassword.Store
	resetLimit *ratelimit.Limiter
}

// New constructs a Handler. secureCookies=false is for local-dev HTTP
// fixtures only; production MUST set it true.
//
// Slice 209: localAS upgrades /auth/local/login into an in-app authorization
// server when non-nil. The web app's signInLocal action sets the atlas_jwt
// cookie from the response body's token field. Pass nil from unit-test
// harnesses or no-OAuth deploys.
func New(
	o *oidc.Authenticator,
	u *users.Store,
	s *sessions.Store,
	secureCookies bool,
	localAS *LocalASConfig,
) *Handler {
	return &Handler{
		oidc:          o,
		users:         u,
		sessions:      s,
		secureCookies: secureCookies,
		localAS:       localAS,
		loginThrottle: newLoginThrottle(time.Now),
	}
}

// AttachGroupDeriver wires the slice-509 group-to-role resolver so an OIDC
// login reconciles the user's group-derived roles from the validated groups
// claim (slice 733 AC-1). Optional: when nil (never attached), OIDC login keeps
// its pre-733 behavior. Set once at startup from cmd/atlas.
func (h *Handler) AttachGroupDeriver(d OIDCGroupDeriver) { h.groupDeriver = d }

// SignInHook is told of each successful web sign-in: password, invite or
// OIDC. It cannot fail the sign-in.
type SignInHook func(ctx context.Context, userID, tenantID uuid.UUID)

// AttachSignInHook wires f. api.Server.AttachAuthHandler calls it.
func (h *Handler) AttachSignInHook(f SignInHook) { h.onSignIn = f }

func (h *Handler) signedIn(ctx context.Context, usr users.User) {
	if h.onSignIn != nil {
		h.onSignIn(ctx, usr.ID, usr.TenantID)
	}
}

// LocalLoginRequest is the JSON body for POST /auth/local/login. TenantID
// may be empty on a single-tenant install; see LocalLogin.
type LocalLoginRequest struct {
	TenantID string `json:"tenant_id"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

// ImplicitTenantResolver answers which tenant a login that names none
// means (#1727): the only tenant on a single-tenant install. It returns
// tenancy.ErrNoTenants or a *tenancy.AmbiguousTenantError when no tenant is
// implied, and never the all-zeros tenant.
type ImplicitTenantResolver interface {
	ImplicitTenant(ctx context.Context) (uuid.UUID, error)
}

// PoolImplicitTenantResolver resolves the implicit tenant with
// tenancy.ResolveImplicitTenantID, the bounded id-only query (#1913). Q must
// be a BYPASSRLS connection: the question is asked before any tenant
// context exists.
type PoolImplicitTenantResolver struct{ Q tenancy.Querier }

// ImplicitTenant implements ImplicitTenantResolver.
func (p PoolImplicitTenantResolver) ImplicitTenant(ctx context.Context) (uuid.UUID, error) {
	return tenancy.ResolveImplicitTenantID(ctx, p.Q)
}

// AttachImplicitTenantResolver lets POST /auth/local/login and the
// /auth/oidc/login + callback routes omit tenant_id on a single-tenant
// install. Without it, tenant_id stays required.
func (h *Handler) AttachImplicitTenantResolver(r ImplicitTenantResolver) { h.implicitTenant = r }

// ErrMsgTenantIDRequired is the 400 body for a login without tenant_id when
// no tenant is implied. It is the same whether the install has no tenant or
// several, and names none: the caller is unauthenticated.
const ErrMsgTenantIDRequired = "tenant_id is required"

// loginTenant picks the tenant for a local or OIDC login. An explicit tenant_id
// wins; the all-zeros id is never accepted. An empty tenant_id falls back
// to the implicit tenant. On failure it returns the HTTP status and message
// to answer with.
func loginTenant(ctx context.Context, raw string, resolver ImplicitTenantResolver) (uuid.UUID, int, string) {
	if raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			return uuid.Nil, http.StatusBadRequest, "invalid tenant_id"
		}
		return id, 0, ""
	}
	if resolver == nil {
		return uuid.Nil, http.StatusBadRequest, ErrMsgTenantIDRequired
	}
	id, err := resolver.ImplicitTenant(ctx)
	var ambiguous *tenancy.AmbiguousTenantError
	switch {
	case err == nil && id != uuid.Nil:
		return id, 0, ""
	case err == nil, errors.Is(err, tenancy.ErrNoTenants), errors.As(err, &ambiguous):
		return uuid.Nil, http.StatusBadRequest, ErrMsgTenantIDRequired
	default:
		slog.ErrorContext(ctx, "login: resolve implicit tenant", "err", err)
		return uuid.Nil, http.StatusInternalServerError, "login failed"
	}
}

// ErrMsgSignInFailed is the body for a server-side failure of the OIDC
// callback. It is one message for every step, so it says nothing about the
// account; the cause goes to the server log.
const ErrMsgSignInFailed = "sign-in could not be completed; start again from the sign-in page, and if it keeps failing contact your administrator"

// LocalLogin verifies (tenant, email, password) and on success establishes
// a session cookie. Returns 401 on any failure (no oracle). tenant_id may be
// omitted on a single-tenant install when an ImplicitTenantResolver is
// attached (#1727).
func (h *Handler) LocalLogin(w http.ResponseWriter, r *http.Request) {
	// #1913: the per-IP bucket runs first, before the body is read.
	if ok, retry := h.loginThrottle.ip.Allow(ratekey.IP(clientIP(r))); !ok {
		writeLoginThrottled(w, retry)
		return
	}
	var req LocalLoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	tenantID, status, msg := loginTenant(r.Context(), req.TenantID, h.implicitTenant)
	if status != 0 {
		writeAuthError(w, status, msg)
		return
	}
	// The per-account key comes from the request alone, so an unknown
	// email is throttled the same as a known one (no existence oracle).
	if ok, retry := h.loginThrottle.account.Allow(loginAccountKey(tenantID, req.Email)); !ok {
		writeLoginThrottled(w, retry)
		return
	}
	ctx, err := tenancy.WithTenant(r.Context(), tenantID.String())
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}
	usr, err := h.users.VerifyLocalLogin(ctx, tenantID, req.Email, req.Password)
	if err != nil {
		if errors.Is(err, users.ErrInvalidCredentials) {
			writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		writeAuthError(w, http.StatusInternalServerError, "login failed")
		return
	}
	h.startLocalSession(ctx, w, r, usr)
}

// startLocalSession answers a proven local sign-in (a password login, or an
// accepted invite): the session cookie, plus the atlas JWT when the AS is
// wired. ctx carries the user's tenant.
func (h *Handler) startLocalSession(ctx context.Context, w http.ResponseWriter, r *http.Request, usr users.User) {
	sess, token, err := h.issueSession(ctx, r, usr, "", "")
	if err != nil {
		httperr.LogCause(r, http.StatusInternalServerError, "local sign-in", err)
		writeAuthError(w, http.StatusInternalServerError, "login failed")
		return
	}
	sessions.SetCookie(w, sess.ID, sess.ExpiresAt, h.secureCookies)

	resp := map[string]any{
		"user_id":   usr.ID,
		"tenant_id": usr.TenantID,
		"display":   usr.DisplayName,
	}
	if token != "" {
		resp["token"] = token
	}

	h.signedIn(ctx, usr)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// OIDCLogin handles GET /auth/oidc/login?tenant_id=...&idp=...
// It generates state + PKCE, looks up the IdP, and 302-redirects to the
// IdP's authorize endpoint. tenant_id may be omitted on a single-tenant
// install, where the sole tenant's IdP config is used (#1761); on a
// multi-tenant install its absence is a 400 naming tenant_id.
// A flow started by another site (Sec-Fetch-Site: cross-site) goes to the
// sign-in page, so that a link elsewhere cannot replace a person's session;
// there they start it themselves. The sign-in page keeps the way back only
// when it is this install's /oauth/authorize (#3519). A request without the
// header starts the flow. The way back to /oauth/authorize follows the
// tenant_id the sign-in form sent.
func (h *Handler) OIDCLogin(w http.ResponseWriter, r *http.Request) {
	returnPath := oidc.SafeReturnPath(r.URL.Query().Get("return_to"))
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		to := "/login"
		if oauthapi.IsAuthorizeReturn(returnPath) {
			to += "?" + url.Values{"from": {returnPath}}.Encode()
		}
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	if q := r.URL.Query(); q.Has("tenant_id") && oauthapi.IsAuthorizeReturn(returnPath) {
		returnPath = oidc.SafeReturnPath(oauthapi.AuthorizeReturnInTenant(returnPath, q.Get("tenant_id")))
		q.Set("return_to", returnPath)
		r = r.Clone(r.Context())
		r.URL.RawQuery = q.Encode()
	}
	forBrowser(w, r, returnPath, h.oidcLogin)
}

func (h *Handler) oidcLogin(w http.ResponseWriter, r *http.Request) {
	if h.refuseWithoutWebToken(w, r) {
		return
	}
	idpName := r.URL.Query().Get("idp")
	if idpName == "" {
		writeAuthError(w, http.StatusBadRequest, "idp query parameter is required")
		return
	}
	tenantID, code, msg := loginTenant(r.Context(), r.URL.Query().Get("tenant_id"), h.implicitTenant)
	if code != 0 {
		writeAuthError(w, code, msg)
		return
	}
	ctx, err := tenancy.WithTenant(r.Context(), tenantID.String())
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}
	result, err := h.oidc.BeginLogin(ctx, oidc.LoginInput{
		TenantID: tenantID,
		IdpName:  idpName,
		ReturnTo: r.URL.Query().Get("return_to"),
	}, h.secureCookies)
	if err != nil {
		if errors.Is(err, oidc.ErrProviderUnavailable) {
			writeOIDCProviderUnavailable(w)
			return
		}
		// #2609: the reason is in the server log (idpconfig.Resolver); the
		// caller is not signed in, so the wire gets a generic message.
		if errors.Is(err, oidc.ErrIdpConfigUnusable) {
			writeAuthError(w, http.StatusServiceUnavailable, ErrMsgSSOConfigUnusable)
			return
		}
		// An unknown provider is the caller's mistake; anything else is ours.
		level := slog.LevelError
		if errors.Is(err, oidc.ErrUnknownIdp) {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "oidc sign-in could not be started",
			"request_id", requestidmw.RequestIDFromContext(ctx),
			"tenant_id", tenantID, "idp", idpName, "err", err)
		writeAuthError(w, http.StatusBadRequest, ErrMsgSSOStartFailed)
		return
	}
	for _, c := range result.Cookies {
		http.SetCookie(w, c)
	}
	http.Redirect(w, r, result.AuthURL, http.StatusFound)
}

// ErrMsgSSOStartFailed is the 400 body when a sign-in cannot be started for
// any other reason. The body is one message for every such cause (the status
// still differs between outcomes); the cause goes to the server log.
const ErrMsgSSOStartFailed = "single sign-on could not be started; try again from the sign-in page, " +
	"and if it keeps failing contact your administrator"

// ErrMsgSSOConfigUnusable is the 503 body when the tenant's saved SSO config
// cannot be used (#2609). Why it cannot (a non-https issuer, a secret that
// does not decrypt) goes to the server log only: the caller has not signed
// in, and the reason describes the organisation's configuration.
const ErrMsgSSOConfigUnusable = "single sign-on is not available for this organisation; " +
	"ask an administrator to check its SSO settings"

// ErrMsgBootstrapAmbiguousTenant is the 409 body for an OIDC first login on
// an install with several tenants and no user. It names no tenant: the
// caller has only proven an IdP login.
const ErrMsgBootstrapAmbiguousTenant = "several organisations exist and no user is provisioned; " +
	"provision the first admin with atlas-cli"

// OIDCCallback handles GET /auth/oidc/callback?code=...&state=...
// It verifies state (CSRF), exchanges code, upserts user, and sets the
// session cookie plus, when the AS is wired, the web app's atlas_jwt cookie,
// then redirects to the flow's return path. The tenant is bound to the flow: /auth/oidc/login sets
// the oidc.TenantCookie, and the callback refuses (400) a resolved tenant
// that differs from it (#1968).
//
// Slice 198 — OIDC-first-install bootstrap branch:
//
// AFTER the OIDC callback succeeds but BEFORE the standard UpsertOIDC
// call, the handler invokes BootstrapFirstInstallOrUpsert. When no user and
// no super_admin exists yet, the bootstrap branch atomically attaches the OIDC user to
// the bootstrap tenant (creating it only when no tenant exists) with the
// admin role + the super_admin grant + the audit-log row, and the handler
// establishes the session against that tenant (the URL query parameter
// is ignored on this branch). With several tenants and no user, no
// tenant is implied: the handler logs the tenant list server-side, clears
// the flow cookies and answers a generic 409 that names no tenant.
//
// On the established-install branch (a user or super_admin exists), the bootstrap call
// returns Bootstrapped=false and the handler falls through to the
// existing UpsertOIDC + session-create path unchanged.
func (h *Handler) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	forBrowser(w, r, oidc.ReturnPath(r, h.secureCookies), h.oidcCallback)
}

// ErrMsgStateMismatch is the 400 body when the callback does not match a flow
// this browser started, or the flow is older than oidc.FlowCookieMaxAge.
const ErrMsgStateMismatch = "this sign-in could not be verified or took too long; " +
	"start again from the sign-in page"

// canMintWebToken reports whether the AS is wired.
func (h *Handler) canMintWebToken() bool {
	return h.localAS != nil && h.localAS.Signer != nil && h.localAS.Resolver != nil
}

// refuseWithoutWebToken refuses a browser a flow that could not end signed in
// to the web app. API clients keep the atlas_session-only sign-in.
func (h *Handler) refuseWithoutWebToken(w http.ResponseWriter, r *http.Request) bool {
	if h.canMintWebToken() || !wantsPage(r) {
		return false
	}
	writeAuthError(w, http.StatusServiceUnavailable, ErrMsgSSOConfigUnusable)
	return true
}

// ErrMsgSSORefused is the 401 body when the IdP answers the flow with an
// error instead of a code, e.g. the person cancelled. The IdP's own text is
// not repeated.
const ErrMsgSSORefused = "the identity provider did not sign you in"

func (h *Handler) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query(); q.Get("error") != "" && q.Get("code") == "" {
		oidc.ClearFlowCookies(w, h.secureCookies)
		writeAuthError(w, http.StatusUnauthorized, ErrMsgSSORefused)
		return
	}
	if h.refuseWithoutWebToken(w, r) {
		oidc.ClearFlowCookies(w, h.secureCookies)
		return
	}
	// The registered redirect URI is fixed and carries no tenant_id, so the
	// tenant the flow was started for comes from its cookie, which the state
	// HMAC covers. Without one, a single-tenant install still resolves it
	// (#1761). An explicit tenant_id is checked against the flow below.
	raw := r.URL.Query().Get("tenant_id")
	if raw == "" {
		if c, cerr := r.Cookie(oidc.CookieName(oidc.TenantCookie, h.secureCookies)); cerr == nil {
			raw = c.Value
		}
	}
	// A browser with neither has no flow left: the cookies expire together.
	if raw == "" && wantsPage(r) {
		oidc.ClearFlowCookies(w, h.secureCookies)
		writeAuthError(w, http.StatusBadRequest, ErrMsgStateMismatch)
		return
	}
	tenantID, code, msg := loginTenant(r.Context(), raw, h.implicitTenant)
	if code != 0 {
		writeAuthError(w, code, msg)
		return
	}
	ctx, err := tenancy.WithTenant(r.Context(), tenantID.String())
	if err != nil {
		writeAuthError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}
	result, err := h.oidc.HandleCallback(ctx, r, tenantID, h.secureCookies)
	if err != nil {
		// #2177: a refused flow is over, so its cookies go with the 400.
		if errors.Is(err, oidc.ErrStateMismatch) {
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusBadRequest, ErrMsgStateMismatch)
			return
		}
		if errors.Is(err, oidc.ErrTenantMismatch) {
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusBadRequest, "tenant does not match the login flow")
			return
		}
		// #2034: the IdP authenticated someone the saved config does not
		// admit. The email stays out of the response.
		if errors.Is(err, oidc.ErrEmailDomainNotAllowed) {
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusForbidden, "email domain not allowed for this organisation")
			return
		}
		// #2609: as at /auth/oidc/login, the reason stays in the server log.
		if errors.Is(err, oidc.ErrIdpConfigUnusable) {
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusServiceUnavailable, ErrMsgSSOConfigUnusable)
			return
		}
		writeSignInFailed(w, r, http.StatusBadGateway, "oidc callback", err)
		return
	}

	// Slice 198 bootstrap branch. The call is a no-op (returns
	// Bootstrapped=false) when the Store has no auth pool wired OR
	// when any user or super_admin exists — i.e., on every login after the first
	// user. The branch returns ErrBootstrapUnavailable when
	// the auth pool isn't wired; on that path we fall through to the
	// existing UpsertOIDC code (which itself enforces the
	// pre-slice-198 "tenant_id required" guarantee).
	boot, bootErr := h.users.BootstrapFirstInstallOrUpsert(r.Context(), users.BootstrapInput{
		Email:       result.Email,
		DisplayName: result.DisplayName,
		Issuer:      result.Issuer,
		Subject:     result.Subject,
	})
	if bootErr != nil && !errors.Is(bootErr, users.ErrBootstrapUnavailable) {
		var ambiguous *tenancy.AmbiguousTenantError
		if errors.As(bootErr, &ambiguous) {
			// Reaching this needs only an IdP login, so the tenant list
			// stays in the server log; the browser gets a generic 409.
			slog.WarnContext(r.Context(), "oidc first login refused: several tenants and no user provisioned",
				"idp_issuer", result.Issuer, "tenants", ambiguous.Error())
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusConflict, ErrMsgBootstrapAmbiguousTenant)
			return
		}
		writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: bootstrap", bootErr)
		return
	}

	var usr users.User
	if boot.Bootstrapped {
		// Bootstrap branch already created the user row under the
		// synthesized tenant. Skip UpsertOIDC and proceed straight to
		// session establishment under the new tenant.
		bootCtx, ctxErr := tenancy.WithTenant(r.Context(), boot.TenantID.String())
		if ctxErr != nil {
			writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: bootstrap tenant context", ctxErr)
			return
		}
		usr, err = h.users.GetByID(bootCtx, boot.TenantID, boot.UserID)
		if err != nil {
			writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: bootstrap reload user", err)
			return
		}
		// Replace ctx so the session creation below writes under the
		// new tenant.
		ctx = bootCtx
	} else {
		usr, err = h.users.UpsertOIDC(ctx, users.UpsertOIDCInput{
			TenantID:      result.TenantID,
			Email:         result.Email,
			DisplayName:   result.DisplayName,
			Issuer:        result.Issuer,
			Subject:       result.Subject,
			EmailVerified: result.EmailVerified,
			IDPConfigID:   result.IDPConfigID,

			TrustUnverifiedEmail: result.TrustUnverifiedEmailForLink,
		})
		if errors.Is(err, users.ErrIdentityConflict) {
			// #1944: the email is held by a user this sign-in may not link
			// to (another IdP principal, a local password, a super_admin),
			// or the IdP says it is unverified. Refuse like a deactivated
			// user; the reason stays in the server log, without the email.
			slog.WarnContext(r.Context(), "oidc sign-in refused: email held by another identity",
				"idp_issuer", result.Issuer, "idp_config_id", result.IDPConfigID)
			oidc.ClearFlowCookies(w, h.secureCookies)
			writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		if err != nil {
			writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: user upsert", err)
			return
		}
	}
	// #1912: the IdP still authenticates a user whose membership an admin
	// revoked (status='disabled') or whom SCIM deprovisioned (active=false).
	// Refuse before any role derivation or session, with the local-login 401.
	if !usr.CanSignIn() {
		oidc.ClearFlowCookies(w, h.secureCookies)
		writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	// Slice 733 AC-1: reconcile the user's group-derived roles from the
	// VALIDATED OIDC groups claim BEFORE minting the session, so the session
	// reflects current group membership. This runs strictly after the ID token
	// was signature/issuer/audience/nonce-verified in HandleCallback above
	// (P0-733-2: only validated claims feed derivation). The resolver REUSES the
	// slice-509 engine (P0-733-1); it fails closed on an unmapped group, holds
	// the last-admin guard, and never touches origin='manual' roles (AC-4). ctx
	// already carries the (possibly bootstrap-synthesized) tenant RLS context.
	// A nil deriver leaves pre-733 behavior. result.Groups is empty when the IdP
	// emits no groups claim — Derive then revokes any stale group-derived roles
	// (subject to the guard), which is the correct reconciliation.
	if h.groupDeriver != nil {
		if derr := h.groupDeriver.DeriveOnLogin(ctx, result.IDPConfigID, usr.ID.String(), result.Groups); derr != nil {
			// The derivation checks the account again; same refusal as
			// the check above.
			if errors.Is(derr, users.ErrSignInNotAllowed) {
				oidc.ClearFlowCookies(w, h.secureCookies)
				writeAuthError(w, http.StatusUnauthorized, "invalid credentials")
				return
			}
			status := http.StatusInternalServerError
			if errors.Is(derr, users.ErrRosterBusy) {
				status = http.StatusServiceUnavailable
			}
			writeSignInFailed(w, r, status, "oidc callback: group-role derivation", derr)
			return
		}
	}

	version, err := h.users.SessionVersion(ctx, usr.ID)
	if err != nil {
		writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: session version", err)
		return
	}
	usr.SessionVersion = version
	sess, token, err := h.issueSession(ctx, r, usr, result.Issuer, result.Subject)
	if err != nil {
		writeSignInFailed(w, r, http.StatusInternalServerError, "oidc callback: session", err)
		return
	}
	sessions.SetCookie(w, sess.ID, sess.ExpiresAt, h.secureCookies)
	if token != "" {
		h.setWebTokenCookie(w, r, token)
	}
	returnTo := oidc.ReturnPath(r, h.secureCookies)
	oidc.ClearFlowCookies(w, h.secureCookies)
	h.signedIn(ctx, usr)
	http.Redirect(w, r, returnTo, http.StatusFound)
}

// webTokenCookie is the cookie the web app reads its bearer from
// (web/lib/auth.ts ATLAS_JWT_COOKIE).
const webTokenCookie = "atlas_jwt"

// setWebTokenCookie signs the browser in to the web app, with the attributes
// the web app gives the cookie after a password sign-in. It is Secure when
// the deployment says so or the request arrived over HTTPS.
func (h *Handler) setWebTokenCookie(w http.ResponseWriter, r *http.Request, token string) {
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	http.SetCookie(w, &http.Cookie{
		Name:     webTokenCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(oauthapi.AccessTokenLifetime / time.Second),
		HttpOnly: true,
		Secure:   h.secureCookies || strings.EqualFold(strings.TrimSpace(proto), "https"),
		SameSite: http.SameSiteLaxMode,
	})
}

// issueSession starts the session for a proven sign-in and, when the AS is
// wired, mints the atlas JWT that goes with it; token is "" otherwise. usr
// carries the session version the sign-in was checked against.
func (h *Handler) issueSession(ctx context.Context, r *http.Request, usr users.User, idpIssuer, idpSubject string) (sessions.Session, string, error) {
	// The token's ID goes on the session row, so that ending the session
	// ends the token.
	now := time.Now().UTC()
	signIn := sessions.SignIn{ID: uuid.NewString(), ExpiresAt: now.Add(time.Hour)}
	sess, err := h.sessions.Create(ctx, sessions.CreateInput{
		TenantID:   usr.TenantID,
		UserID:     usr.ID,
		IdpIssuer:  idpIssuer,
		IdpSubject: idpSubject,
		UserAgent:  userAgent(r),
		IPAddress:  clientIP(r),
		Version:    usr.SessionVersion,
		SignIn:     &signIn,
	})
	if err != nil {
		return sessions.Session{}, "", fmt.Errorf("create session: %w", err)
	}

	// The token uses the same claim shape as the OAuth code-redemption path
	// (buildAtlasClaimsForUser in internal/api/oauth/pkce.go) so jwtmw
	// accepts both uniformly.
	if !h.canMintWebToken() {
		return sess, "", nil
	}
	identity, err := h.localAS.Resolver.ResolveForOAuth(ctx, usr.ID, usr.TenantID)
	if err != nil {
		return sessions.Session{}, "", fmt.Errorf("resolve user authorization: %w", err)
	}
	token, err := h.localAS.Signer.Sign(ctx, jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    h.localAS.Issuer,
			Subject:   "user:" + usr.ID.String(),
			Audience:  []string{h.localAS.Issuer},
			ExpiresAt: signIn.ExpiresAt.Unix(),
			IssuedAt:  now.Unix(),
			NotBefore: now.Unix(),
			ID:        signIn.ID,
		},
		IDPIssuer:        idpIssuer,
		CurrentTenantID:  identity.CurrentTenantID,
		AvailableTenants: identity.AvailableTenants,
		Roles:            identity.Roles,
		SuperAdmin:       identity.SuperAdmin,
		SessionVersion:   usr.SessionVersion,
		WebSignIn:        true,
	})
	if err != nil {
		return sessions.Session{}, "", fmt.Errorf("sign token: %w", err)
	}
	return sess, token, nil
}

// Logout handles POST /auth/logout. It ends the session the atlas_session
// cookie names, and the tokens minted from it, then clears the cookie. No
// cookie, or a repeat for an ended session, is a 204. The cookie alone does not
// carry the tenant row-level security needs: it is the X-Tenant-Id header, or
// the sole tenant of a single-tenant install; without either it is a 400. Name
// the home tenant, not one switched to: a tenant that does not hold the session
// looks to row-level security like an unknown session, and both are a 404. A
// 400, 404 or failed revoke keeps the cookie, so the caller can try again.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessions.CookieName)
	if err == nil && c.Value != "" {
		tenantID, status, _ := loginTenant(r.Context(), r.Header.Get("X-Tenant-Id"), h.implicitTenant)
		switch {
		case status == http.StatusBadRequest:
			writeAuthError(w, status, "the X-Tenant-Id header must name the session's home tenant")
			return
		case status != 0:
			writeAuthError(w, status, "logout failed")
			return
		}
		found, err := h.endSession(r, tenantID, c.Value)
		if err != nil {
			httperr.WriteInternal(w, r, "logout", err)
			return
		}
		if !found {
			writeAuthError(w, http.StatusNotFound, "no session to end in this tenant")
			return
		}
	}
	sessions.ClearCookie(w, h.secureCookies)
	w.WriteHeader(http.StatusNoContent)
}

// endSession reports whether the tenant holds the session.
func (h *Handler) endSession(r *http.Request, tenantID uuid.UUID, id string) (bool, error) {
	ctx, err := tenancy.WithTenant(r.Context(), tenantID.String())
	if err != nil {
		return false, err
	}
	userID, signIns, found, err := h.sessions.Revoke(ctx, tenantID, id)
	if err != nil || !found {
		return false, err
	}
	return true, h.sessions.EndSignIns(ctx, signIns, oauthapi.AccessTokenLifetime, "user:"+userID.String(), ClientIP(r))
}

// writeSignInFailed logs the cause and answers ErrMsgSignInFailed.
func writeSignInFailed(w http.ResponseWriter, r *http.Request, status int, op string, err error) {
	httperr.LogCause(r, status, op, err)
	writeAuthError(w, status, ErrMsgSignInFailed)
}

func writeAuthError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeOIDCProviderUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":       "auth_provider_unavailable",
		"retry_after": 30,
	})
}

// ResolveSession is a helper for middleware: given a request, parse the
// atlas_session cookie, read the session from the DB, and return the
// session record. Returns an error when the cookie is missing or the
// session is invalid. The middleware uses the session.TenantID for
// downstream RLS plumbing.
func (h *Handler) ResolveSession(r *http.Request, tenantID uuid.UUID) (sessions.Session, error) {
	c, err := r.Cookie(sessions.CookieName)
	if err != nil {
		return sessions.Session{}, err
	}
	return h.sessions.Read(r.Context(), tenantID, c.Value)
}

// IdleTimeout is the longest the platform tolerates between session
// reads before retiring the session via expiry. Hint for documentation;
// the actual TTL is configured in sessions.NewStore.
const IdleTimeout = 7 * 24 * time.Hour
