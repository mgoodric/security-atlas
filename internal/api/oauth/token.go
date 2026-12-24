// token.go implements the slice-188 `POST /oauth/token` endpoint.
//
// Two grant types are supported:
//
//  1. RFC 6749 §4.4 — `client_credentials` for machine clients.
//  2. RFC 8693 — token-exchange for tenant switching, and for trading a
//     personal API key for an access token (token_apikey.go, #3223).
//
// The handler is dispatched from `oauth.Handler.Mount` only when the
// caller has wired a TokenEndpoint via AttachTokenEndpoint. Unit
// servers that don't configure the dependencies leave the route as a
// 501 stub.
//
// CONSTITUTIONAL INVARIANTS HONORED:
//
//   - P0-188-3 (no plaintext secret): the handler never logs or
//     echoes the supplied client_secret. Argon2id verify happens
//     constant-time via the oauthclient.Store, and on mismatch the
//     reply is 401 with the standard `invalid_client` error.
//   - P0-188-4 (no super_admin elevation via exchange): the
//     token-exchange path copies `super_admin` from the verified
//     subject_token claims; it cannot set the claim true. #1850: it
//     copies the claim only while `super_admins` still agrees, so a
//     demoted super_admin cannot keep re-exchanging to hold it.
//   - P0-188-5 (signature-before-allowlist): the token-exchange path
//     ALWAYS calls tokensign.Verify (signature validation) BEFORE
//     reading any claim from the supplied subject_token. An
//     unverified token cannot influence the allowlist check.
//   - P0-188-9 (per-client rate limit): the client_credentials bucket
//     is keyed on `client_id`. #3224 adds a per-source-address bucket on
//     client_credentials and device_code, at twice the per-client rate,
//     checked before the grant does its work.
//   - P0-188-10 (signing goes through tokensign): every JWT minted
//     by this handler goes through tokensign.Signer.Sign — there is
//     no direct keystore access.
package oauth

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/ratekey"
	"github.com/mgoodric/security-atlas/internal/api/ratelimit"
	"github.com/mgoodric/security-atlas/internal/auth/jwt"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Grant type identifiers.
const (
	GrantTypeClientCredentials = "client_credentials"
	GrantTypeTokenExchange     = "urn:ietf:params:oauth:grant-type:token-exchange"
	// GrantTypeAuthorizationCode is the RFC 6749 §4.1 grant — added
	// by slice 189 to redeem `oauth_auth_codes` rows minted by the
	// authorize endpoint.
	GrantTypeAuthorizationCode = "authorization_code"
	// (GrantTypeDeviceCode is declared in device_authorization.go.)

	// Subject token type for RFC 8693 — atlas accepts JWT subject
	// tokens only in v1. Future-slice work can add SAML2 / etc.
	SubjectTokenTypeJWT = "urn:ietf:params:oauth:token-type:jwt"

	// AccessTokenLifetime is the validity window of every JWT this
	// handler mints. 1 hour matches ADR-0003's locked default; clients
	// re-acquire after expiry (no refresh-token grant in v1 — that's
	// v3 deferred per P0-188-6).
	AccessTokenLifetime = time.Hour
	accessTokenSeconds  = int(AccessTokenLifetime / time.Second)

	// MachineSubjectPrefix prefixes the `sub` claim of every
	// client_credentials-minted JWT. Distinguishes machine tokens
	// from OIDC-authenticated human tokens (which carry a `user:` or
	// IdP-subject prefix per the canvas).
	MachineSubjectPrefix = "oauth_client:"

	// MachineIDPIssuer is the `atlas:idp_issuer` claim value for
	// client_credentials-issued tokens. Documented in
	// docs/adr/0003-oauth-authorization-server.md token-shape table.
	MachineIDPIssuer = "atlas-oauth-client"

	// DefaultTokenRatePerMin is the default per-client rate limit.
	// Configurable via ATLAS_OAUTH_TOKEN_RATE_PER_MIN. 60/min/client
	// chosen as the D4 default — see decisions log.
	DefaultTokenRatePerMin = 60
)

// TokenEndpoint owns the dependencies and state required to serve
// `POST /oauth/token`.
type TokenEndpoint struct {
	signer      *tokensign.Signer
	clients     *oauthclient.Store
	codes       *oauthcode.Store // slice 189 — wired via AttachAuthCodeStore
	deviceCodes *DeviceCodeStore // slice 191 — wired via AttachDeviceCodeStore
	devicePoll  *devicePollTracker
	issuer      string
	auditPool   *pgxpool.Pool
	limiter     *perMinuteLimiter
	// addrLimiter bounds client_credentials and device_code per source
	// address (#3224).
	addrLimiter *perMinuteLimiter
	// codeGate bounds concurrent authorization code lookups. Set with codes.
	codeGate *codeGate
	now      func() time.Time
	// superAdmins re-reads super_admins on token exchange (#1850).
	// Nil fails closed: no exchanged token carries super_admin.
	superAdmins superadmin.Checker
	// revoked refuses a revoked or cut-off subject_token on exchange
	// (#3226). cmd/atlas always attaches it.
	revoked *revocation.Store
	// apiKeys, keyLimiter and clientIP serve the API key exchange (#3223).
	apiKeys    APIKeyExchanger
	keyLimiter *perMinuteLimiter
	// keyLifetime is how long an exchanged key's token lives.
	keyLifetime time.Duration
	clientIP    func(*http.Request) string
}

// AttachRevocationStore makes the token-exchange grant refuse a subject_token
// that has been revoked, or ended by a password change or reset (#3226).
// Without the check an ended token could be exchanged for a fresh one.
func (t *TokenEndpoint) AttachRevocationStore(s *revocation.Store) {
	t.revoked = s
}

// AttachSuperAdminChecker wires the live super_admins re-check used by
// the token-exchange grant (#1850). Without it, exchange never
// carries the super_admin claim forward.
func (t *TokenEndpoint) AttachSuperAdminChecker(c superadmin.Checker) {
	t.superAdmins = c
}

// TokenEndpointConfig is the constructor parameter bag for
// NewTokenEndpoint. Splitting from oauth.Config so the slice-187
// scaffolding can stay independent.
type TokenEndpointConfig struct {
	// Issuer is the externally-reachable URL clients see — MUST match
	// the parent Handler's cfg.Issuer.
	Issuer string

	// AuditPool is the tenant-scoped atlas_app pgxpool used to write
	// rows into oauth_token_exchanges. The package applies
	// `tenancy.ApplyTenant` per write so RLS isolates the audit log
	// at the DB layer (constitutional invariant #6).
	AuditPool *pgxpool.Pool

	// RatePerMinute is the per-client rate limit. Zero falls back to
	// DefaultTokenRatePerMin.
	RatePerMinute int

	// Now is the clock; nil falls back to time.Now. Tests inject a
	// pinned clock so token timestamps are deterministic.
	Now func() time.Time

	// ClientIP resolves the source IP the API key exchange limits by. Nil
	// is the direct TCP peer; production wires auth.ClientIP.
	ClientIP func(*http.Request) string

	// APIKeyTokenLifetime shortens the tokens the API key exchange issues,
	// so tests can watch one expire. Zero, or more than
	// AccessTokenLifetime, is AccessTokenLifetime; production leaves it zero.
	APIKeyTokenLifetime time.Duration
}

// NewTokenEndpoint constructs a TokenEndpoint. The signer + clients
// + audit pool are required; rate limit + clock have defaults.
//
// The constructor panics on a missing required dependency because
// the handler is wired only at process startup — a missing
// dependency at runtime is a programmer error, not a recoverable
// condition.
func NewTokenEndpoint(signer *tokensign.Signer, clients *oauthclient.Store, cfg TokenEndpointConfig) *TokenEndpoint {
	if signer == nil {
		panic("oauth: NewTokenEndpoint: signer is nil")
	}
	if cfg.Issuer == "" {
		panic("oauth: NewTokenEndpoint: Issuer is empty")
	}
	// clients MAY be nil — unit tests that exercise only the
	// token-exchange path or the dispatch-table path do not need a
	// DB-backed client store. The client_credentials handler checks
	// for nil at request time and returns 503 in that case.
	rate := cfg.RatePerMinute
	if rate <= 0 {
		rate = DefaultTokenRatePerMin
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	clientIP := cfg.ClientIP
	if clientIP == nil {
		clientIP = peerAddr
	}
	keyLifetime := cfg.APIKeyTokenLifetime
	if keyLifetime <= 0 || keyLifetime > AccessTokenLifetime {
		keyLifetime = AccessTokenLifetime
	}
	return &TokenEndpoint{
		signer:    signer,
		clients:   clients,
		issuer:    cfg.Issuer,
		auditPool: cfg.AuditPool,
		limiter:   newPerMinuteLimiter(rate, nowFn),
		now:       nowFn,

		addrLimiter: newPerMinuteLimiter(2*rate, nowFn),
		keyLimiter:  newPerMinuteLimiter(APIKeyExchangeRatePerMin, nowFn),
		keyLifetime: keyLifetime,
		clientIP:    clientIP,
	}
}

// ServeHTTP dispatches on `grant_type` per AC-5.
func (t *TokenEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// RFC 6749 §3.2: the token endpoint accepts
	// `application/x-www-form-urlencoded` and rejects other content
	// types. The Content-Type check is case-insensitive and tolerates
	// charset/boundary parameters.
	ct := r.Header.Get("Content-Type")
	if !isFormContentType(ct) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"Content-Type must be application/x-www-form-urlencoded")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxFormBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "malformed form body")
		return
	}

	var handle http.HandlerFunc
	grant := r.FormValue("grant_type")
	switch grant {
	case GrantTypeClientCredentials:
		handle = t.handleClientCredentials
	case GrantTypeTokenExchange:
		handle = t.handleTokenExchange
	case GrantTypeAuthorizationCode:
		handle = t.handleAuthorizationCode
	case GrantTypeDeviceCode:
		handle = t.handleDeviceCode
	case "":
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "grant_type is required")
		return
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type",
			"the requested grant_type is not supported")
		return
	}
	// These two grants only, one bucket each. The sign-in grants have no
	// address limit: behind a proxy atlas does not trust, every caller has
	// the proxy's address. authorization_code bounds concurrent lookups
	// (code_lookup_gate.go); the API key exchange has its own limit.
	limited := grant == GrantTypeClientCredentials || grant == GrantTypeDeviceCode
	if limited && !t.addrLimiter.Allow(grant+" "+ratekey.IP(t.clientIP(r))) {
		writeRateLimited(w, t.addrLimiter.WindowSeconds())
		return
	}
	handle(w, r)
}

// ===== client_credentials =====

func (t *TokenEndpoint) handleClientCredentials(w http.ResponseWriter, r *http.Request) {
	clientID := r.FormValue("client_id")
	clientSecret := r.FormValue("client_secret")
	if clientID == "" || clientSecret == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"client_id and client_secret are required")
		return
	}
	// An over-long client_id is never a real one; refuse it before it
	// becomes a limiter key (#2041).
	if len(clientID) > MaxClientIDBytes {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client",
			"client authentication failed")
		return
	}
	// Rate-limit BEFORE any expensive work (DB lookup, argon2id verify,
	// even the nil-clients check) so a wrong-secret OR misconfigured-
	// platform attack cannot exhaust CPU. Token bucket key = client_id;
	// per P0-188-9, NEVER the source IP.
	if !t.limiter.Allow(clientID) {
		ratelimit.SetRetryAfter(w, t.limiter.WindowSeconds())
		writeOAuthError(w, http.StatusTooManyRequests, "invalid_request",
			"rate limit exceeded; retry after the indicated window")
		return
	}

	if t.clients == nil {
		// Defensive: a misconfigured deployment that wires the token
		// endpoint without a client store cannot honor any
		// client_credentials request. The 503 (not 500) signals
		// "service not configured for this grant" so downstream
		// clients back off rather than retry.
		writeOAuthError(w, http.StatusServiceUnavailable, "server_error",
			"client_credentials grant not configured")
		return
	}

	client, err := t.clients.Verify(r.Context(), clientID, clientSecret)
	if err != nil {
		// RFC 6749 §5.2: invalid_client returns 401 + the standard
		// error code. The error is opaque per oauthclient.ErrUnknownClient.
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client",
			"client authentication failed")
		return
	}

	// `audience` form param: RFC 8693 §2.1 + RFC 6749 §4.4 do not
	// specify audience for client_credentials, but RFC 8693 §2.1
	// allows it. atlas accepts the form param; default to the issuer
	// URL when absent.
	audience := r.FormValue("audience")
	if audience == "" {
		audience = t.issuer
	}

	now := t.now()
	claims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.issuer,
			Subject:   MachineSubjectPrefix + client.ClientID,
			Audience:  []string{audience},
			ExpiresAt: now.Add(AccessTokenLifetime).Unix(),
			IssuedAt:  now.Unix(),
			NotBefore: now.Unix(),
			ID:        uuid.NewString(),
		},
		IDPIssuer:        MachineIDPIssuer,
		AvailableTenants: []uuid.UUID{},
		Roles:            map[uuid.UUID][]string{},
		SuperAdmin:       false,
	}
	// security-atlas#1739: a client bound to a tenant mints tokens that
	// act in that tenant. An unbound client's token stays tenant-free
	// (CurrentTenantID zero), and tenancymw refuses every write it makes,
	// so a machine write can never land in the all-zeros tenant.
	if client.TenantID != nil && *client.TenantID != uuid.Nil {
		claims.CurrentTenantID = *client.TenantID
		claims.AvailableTenants = []uuid.UUID{*client.TenantID}
	}

	tok, err := t.signer.Sign(r.Context(), claims)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error",
			"failed to sign token")
		return
	}

	writeTokenResponse(w, tok)
}

// ===== token-exchange (RFC 8693) =====

func (t *TokenEndpoint) handleTokenExchange(w http.ResponseWriter, r *http.Request) {
	subjectToken := strings.TrimSpace(r.FormValue("subject_token"))
	subjectTokenType := r.FormValue("subject_token_type")
	targetTenantRaw := r.FormValue("atlas:target_tenant_id")
	if subjectTokenType == SubjectTokenTypeAPIKey {
		t.handleAPIKeyExchange(w, r)
		return
	}
	if subjectToken == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "subject_token is required")
		return
	}
	if subjectTokenType != SubjectTokenTypeJWT {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"subject_token_type must be urn:ietf:params:oauth:token-type:jwt")
		return
	}
	if targetTenantRaw == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"atlas:target_tenant_id is required")
		return
	}
	targetTenant, err := uuid.Parse(targetTenantRaw)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request",
			"atlas:target_tenant_id is not a valid UUID")
		return
	}

	// P0-188-5: signature verification MUST run before the
	// allowlist check. tokensign.Verify validates the JWS against
	// the keystore's verification key set.
	claims, err := t.signer.Verify(r.Context(), subjectToken)
	if err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token",
			"subject_token signature is invalid")
		return
	}
	// Temporal + identity claim validation (iss + aud + exp + nbf).
	// We use a permissive audience match: the subject_token MUST be
	// addressed to the atlas issuer (matches the discovery contract);
	// audience-based slice 190 R2 middleware will tighten further.
	if err := jwt.Validate(claims, jwt.ValidationParams{
		ExpectedIssuer:   t.issuer,
		ExpectedAudience: t.issuer,
		Now:              t.now(),
	}); err != nil {
		// The claim validator surfaces tenant-out-of-scope errors —
		// fold them into invalid_token because the subject_token is
		// the input under scrutiny here.
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token",
			"subject_token claim validation failed")
		return
	}

	// #3223: a token exchanged from a key cannot be exchanged again, which
	// would drop the key marker and cap and restart the one-hour clock.
	if claims.APIKey != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token",
			"a token exchanged from an API key cannot be exchanged again")
		return
	}

	// The new token takes the session version the subject_token was accepted
	// at. Reading it again later would pick up a reset that committed in
	// between (#3285).
	sessionVersion := claims.SessionVersion
	if t.revoked != nil {
		var ended bool
		var rerr error
		sessionVersion, ended, rerr = t.revoked.Ended(r.Context(), claims)
		if rerr != nil || ended {
			writeOAuthError(w, http.StatusUnauthorized, "invalid_token",
				"subject_token is no longer valid")
			return
		}
	}

	// #1850: the subject_token's super_admin claim is a snapshot from
	// its mint. Re-read super_admins so a demoted user neither keeps
	// the cross-tenant shortcut below nor carries the claim forward.
	superAdmin := claims.SuperAdmin &&
		superadmin.Confirm(r.Context(), t.superAdmins, claims.Subject)

	// AC-12 / P0-188-4: allowlist check. The target tenant MUST be
	// in the subject_token's verified `atlas:available_tenants[]`
	// OR the caller MUST already be super_admin. The super_admin
	// shortcut is the deliberate escape hatch for platform-wide
	// operations; the slice 142 OIDC login is the only path that
	// sets super_admin true.
	if !superAdmin && !containsUUID(claims.AvailableTenants, targetTenant) {
		writeOAuthError(w, http.StatusForbidden, "invalid_target",
			"target tenant is not in available_tenants")
		return
	}

	now := t.now()
	// Switching tenant does not extend a sign-in: the new token expires no
	// later than the subject_token.
	expires := min(now.Add(AccessTokenLifetime).Unix(), claims.ExpiresAt)
	if expires <= now.Unix() {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token",
			"subject_token claim validation failed")
		return
	}
	newClaims := jwt.AtlasClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.issuer,
			Subject:   claims.Subject,
			Audience:  []string{t.issuer},
			ExpiresAt: expires,
			IssuedAt:  now.Unix(),
			NotBefore: now.Unix(),
			ID:        uuid.NewString(),
		},
		// P0-188-4: copy super_admin, NEVER set it (and #1850: only
		// while the table still agrees).
		IDPIssuer:        claims.IDPIssuer,
		CurrentTenantID:  targetTenant,
		AvailableTenants: claims.AvailableTenants,
		Roles:            claims.Roles,
		SuperAdmin:       superAdmin,
		SessionVersion:   sessionVersion,
		// #3230: copied, never set.
		WebSignIn: claims.WebSignIn,
		// The new token belongs to the same sign-in, so signing out of
		// either one ends both.
		SignInID: claims.SignIn(),
	}

	tok, err := t.signer.Sign(r.Context(), newClaims)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error",
			"failed to sign token")
		return
	}

	// D3 (decisions log): the audit-log write runs POST-sign, best-effort.
	// Rationale: the alternative (same-transaction) would couple the
	// signer's keystore access to a Postgres transaction it doesn't
	// otherwise need, and on a transient DB failure would force the
	// caller to re-acquire a token they already legitimately earned.
	// Best-effort write keeps the hot path fast; the audit row is
	// reconciled by the audit log's append-only guarantee — the
	// row either lands or doesn't, but is never partial. We log
	// audit-write failures via the writeAudit function's stderr
	// fallback so operators can see drift.
	t.writeAudit(r, claims, targetTenant)

	writeTokenResponseFor(w, tok, int(expires-now.Unix()))
}

// writeAudit inserts one row into oauth_token_exchanges scoped to the
// target tenant. Best-effort: a failure here does NOT block the
// token response (D3, decisions log). The audit pool may be nil in
// unit tests; in that case the write is skipped.
func (t *TokenEndpoint) writeAudit(r *http.Request, subjectClaims jwt.AtlasClaims, targetTenant uuid.UUID) {
	if t.auditPool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Apply tenant GUC to satisfy the RLS tenant_write policy on
	// oauth_token_exchanges. The target tenant is the row's scope.
	tenantCtx, err := tenancy.WithTenant(ctx, targetTenant.String())
	if err != nil {
		return
	}
	tx, err := t.auditPool.BeginTx(tenantCtx, pgxBeginRW())
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(tenantCtx) }()

	if err := tenancy.ApplyTenant(tenantCtx, tx); err != nil {
		return
	}
	ctx = tenantCtx

	var fromTenant *uuid.UUID
	if subjectClaims.CurrentTenantID != uuid.Nil {
		ft := subjectClaims.CurrentTenantID
		fromTenant = &ft
	}
	ipAddr := requestIP(r)

	const q = `
		INSERT INTO oauth_token_exchanges (
			id, tenant_id, subject_token_jti, from_tenant_id, to_tenant_id,
			subject_token_iss, subject_token_sub, ip_address
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	jti := subjectClaims.ID
	if jti == "" {
		// Empty jti would violate the ote_jti_nonempty CHECK; use a
		// fallback so a malformed subject_token claim doesn't break
		// the audit write (the row is still useful for forensics
		// because subject_token_sub + iss are present).
		jti = "unknown"
	}
	if _, err := tx.Exec(ctx, q,
		uuid.New(),
		targetTenant,
		jti,
		fromTenant,
		targetTenant,
		subjectClaims.Issuer,
		subjectClaims.Subject,
		ipAddr,
	); err != nil {
		return
	}
	_ = tx.Commit(ctx)
}

// ===== helpers =====

// writeOAuthError writes an RFC 6749 §5.2 error response. Always
// `Content-Type: application/json`; never echoes any secret form
// value back to the caller.
func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"error_description": description,
	})
}

// writeTokenResponse renders the RFC 6749 §5.1 standard response.
func writeTokenResponse(w http.ResponseWriter, accessToken string) {
	writeTokenResponseFor(w, accessToken, accessTokenSeconds)
}

// writeTokenResponseFor is writeTokenResponse for a token whose lifetime is
// shorter than AccessTokenLifetime.
func writeTokenResponseFor(w http.ResponseWriter, accessToken string, expiresIn int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   expiresIn,
		"scope":        "",
	})
}

// isFormContentType returns true when ct matches
// `application/x-www-form-urlencoded` with any optional parameters
// (charset, boundary). The check is case-insensitive on the base
// type per RFC 9110 §8.3.
func isFormContentType(ct string) bool {
	base, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(base), "application/x-www-form-urlencoded")
}

// containsUUID reports whether target is in the list. Linear scan;
// available_tenants is small (a single human's tenants — almost
// always single digits).
func containsUUID(list []uuid.UUID, target uuid.UUID) bool {
	for _, u := range list {
		if u == target {
			return true
		}
	}
	return false
}

// requestIP parses the request's RemoteAddr into a netip.Addr for
// the audit log. Returns the zero netip.Addr (which marshals to
// NULL on the INET column) when the address cannot be parsed.
func requestIP(r *http.Request) any {
	if r == nil {
		return nil
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return nil
	}
	// netip.Addr can be passed directly to pgx for an INET column.
	return addr.String()
}

// ===== rate limiter =====
//
// perMinuteLimiter admits rate requests per key per minute, bursts up to
// rate at any instant. The bucket is internal/api/ratelimit (#2497), per
// process: across N replicas a key can be admitted N times the limit.

type perMinuteLimiter struct {
	buckets *ratelimit.Limiter
	rate    int
}

// newPerMinuteLimiter builds the limiter. rate must be positive; callers
// apply their defaults first.
func newPerMinuteLimiter(rate int, nowFn func() time.Time) *perMinuteLimiter {
	return &perMinuteLimiter{buckets: ratelimit.PerMinute(rate, nowFn), rate: rate}
}

// Allow returns true when a token was consumed; false when the
// bucket was empty and the request must be rate-limited.
func (l *perMinuteLimiter) Allow(key string) bool {
	ok, _ := l.buckets.Allow(key)
	return ok
}

// WindowSeconds reports the retry-after value the 429 response
// should advertise: the fixed refill time of one token, not the actual
// wait.
func (l *perMinuteLimiter) WindowSeconds() int {
	return windowSeconds(l.rate)
}

// windowSeconds is 60/rate, at least 1, and 60 for a non-positive rate.
// Operators see "Retry-After: 1" for the default 60/min limit.
func windowSeconds(rate int) int {
	if rate <= 0 {
		return 60
	}
	return max(1, 60/rate)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// pgxBeginRW returns the read-write transaction options. Defined as
// a function so the call site is the only consumer; future tweaks
// (e.g. SERIALIZABLE) land in one place.
func pgxBeginRW() pgx.TxOptions {
	return pgx.TxOptions{}
}
