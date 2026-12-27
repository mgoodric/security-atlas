// Slice 073: public install-state endpoint + elevated mark-first-signin
// handler. Both surfaces back the first-time login UX in web/app/login.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/platform"
)

// PlatformStatus is the narrow interface over *platform.Status that the
// HTTP handlers depend on. Lets us test the handlers with a fake without
// touching the database.
type PlatformStatus interface {
	IsFirstInstall(ctx context.Context) (bool, error)
	MarkFirstSignin(ctx context.Context, at time.Time) (bool, error)
	// BootstrapTenantID returns the canonical bootstrap-tenant id during
	// fresh-install state. Returns uuid.Nil with a nil error when no
	// bootstrap tenant can be resolved — the handler treats that as
	// "no tenant_id to include" and degrades gracefully (slice 210).
	BootstrapTenantID(ctx context.Context) (uuid.UUID, error)
	// TenantCount returns how many real tenants exist (the all-zeros row
	// excluded). install-state reports single_tenant from it (#1756).
	TenantCount(ctx context.Context) (int, error)
	// SignInEndsFirstInstall reports whether this user's sign-in to this
	// tenant ends the first-install state.
	SignInEndsFirstInstall(ctx context.Context, userID, tenantID uuid.UUID) (bool, error)
}

// AttachPlatformStatus wires the slice-073 Status reader/writer onto the
// server. cmd/atlas constructs it once at startup with the app pool (for
// the public read) and the migrate pool (for the elevated write). Unit
// servers leave it nil and the install-state routes return 503 — the
// fresh-install detection cannot proceed without a DB.
func (s *Server) AttachPlatformStatus(ps PlatformStatus) {
	s.platformStatus = ps
}

// AttachBootstrapTokenPath registers the on-disk location of the
// bootstrap-token file. cmd/atlas sets it at startup based on
// ATLAS_DATA_DIR; on first sign-in the platform deletes the file as
// part of the mark-first-signin handler. Unit servers leave it empty
// and the handler skips the file step.
func (s *Server) AttachBootstrapTokenPath(path string) {
	s.bootstrapTokenPath = path
}

// AttachLogger wires the platform logger onto the server for handlers
// that log non-request-bound events (slice-073 bootstrap-token deletion
// is the first such surface; the needs-attention large-read warning,
// #2783, is another). Unit servers leave it nil and the handlers use
// slog.Default(). Attach it before the router is built (RunHTTP).
func (s *Server) AttachLogger(l *slog.Logger) {
	s.logger = l
}

// installStateResponse is the public response shape for GET /v1/install-state.
//
// Slice 210: TenantID is included only on fresh-install responses, and only
// when a bootstrap tenant can be resolved (see PlatformStatus.BootstrapTenantID).
// `omitempty` keeps the response shape unchanged for post-first-install
// installs (which never carry a tenant_id) and for the graceful-degradation
// path where the tenant lookup failed.
//
// #1756: SingleTenant is true when exactly one tenant exists, at any point
// in the install's life. /login then signs in by email and password without
// naming a tenant: POST /auth/local/login resolves the only tenant server
// side. It is a boolean, not the tenant id, so the endpoint names no
// tenant once first install is over.
type installStateResponse struct {
	FirstInstall bool   `json:"first_install"`
	TenantID     string `json:"tenant_id,omitempty"`
	SingleTenant bool   `json:"single_tenant"`
	// SSO is true when a tenant has saved SSO settings and a sign-in through
	// them can finish (#3335). Omitted otherwise. Like SingleTenant it names
	// no tenant and no identity provider.
	SSO bool `json:"sso,omitempty"`
}

// handleInstallState answers GET /v1/install-state with
// {"first_install": bool}. The endpoint is INTENTIONALLY public — same
// precedent as /health (slice 037) and /v1/version (slice 072 parallel).
// "Is this a fresh install?" is platform metadata, not tenant data
// (P0-A4).
//
// Cache-Control: no-store because the flag flips at first sign-in and
// the UI needs to see it flip without a CDN or browser caching the
// pre-flip value.
//
// Failures return 503 with a generic error: this endpoint is a hint to
// the UI, not a hard dependency. The login page renders the existing
// copy when the endpoint errors (production-safe fallback).
func (s *Server) handleInstallState(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.platformStatus == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"install state not configured"}`))
		return
	}
	first, err := s.platformStatus.IsFirstInstall(r.Context())
	if err != nil {
		// Logging is best-effort; the response is the hint to the UI.
		s.installLogger().Warn("install-state read failed", slog.String("error", err.Error()))
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"install state unavailable"}`))
		return
	}
	resp := installStateResponse{FirstInstall: first}
	// Slice 210 — when in fresh-install state, resolve the bootstrap
	// tenant id so slice 209's login form can auto-populate its hidden
	// `tenant_id` field. Failure is non-fatal: a backend hiccup must not
	// break the login render. The endpoint stays HTTP 200 with the field
	// omitted (P0-A3: post-first-install responses are unchanged).
	if first {
		tid, terr := s.platformStatus.BootstrapTenantID(r.Context())
		if terr != nil {
			s.installLogger().Warn("install-state bootstrap-tenant lookup failed",
				slog.String("error", terr.Error()))
		} else if tid != uuid.Nil {
			resp.TenantID = tid.String()
		}
	}
	// #1756 — a failed count is non-fatal too: single_tenant stays false
	// and /login asks for the tenant, which still signs in.
	n, cerr := s.platformStatus.TenantCount(r.Context())
	if cerr != nil {
		s.installLogger().Warn("install-state tenant count failed",
			slog.String("error", cerr.Error()))
	}
	resp.SingleTenant = cerr == nil && n == 1
	if s.authHandler != nil {
		sso, serr := s.authHandler.SSOAvailable(r.Context())
		if serr != nil {
			s.installLogger().Warn("install-state sso lookup failed", slog.String("error", serr.Error()))
		}
		resp.SSO = serr == nil && sso
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// markFirstSigninResponse is the response shape for the elevated POST
// /v1/install/mark-first-signin endpoint.
//
// RevokedCredentialIDs lists the bootstrap-recovery keys this sign-in
// revoked (#1892). RecoveryKeyKept is true when the caller is itself a
// recovery key: it is left live, to expire on its TTL. It is an API key,
// which the HTTP API refuses, so it opens no web session (#3375).
type markFirstSigninResponse struct {
	Marked               bool     `json:"marked"`
	FileDelete           bool     `json:"file_deleted"`
	RevokedCredentialIDs []string `json:"revoked_credential_ids"`
	RecoveryKeyKept      bool     `json:"recovery_key_kept"`
}

// handleMarkFirstSignin flips platform_status.first_signin_at if it is
// currently NULL AND, on the first successful flip, atomically deletes
// the bootstrap-token file at the configured path.
//
// This handler is NOT public — the slice's anti-criterion is that a
// bearer is required (so a drive-by attacker cannot flip the marker and
// trick the login UX into hiding the fresh-install guidance for the
// next operator). The bearer auth middleware applied by httpHandler
// already gates this route, and the handler also requires an admin
// credential (#1906): the first flip revokes the bootstrap-recovery keys,
// so a low-privilege key calling it first after a reset would cut the
// operator off from the recovery path. The recovery key is itself an admin
// key, and a super_admin JWT bridges to IsAdmin, so both are admitted. The
// leading /v1/install path lives outside any /_internal namespace: the
// bearer-auth middleware is the access control, not a path-prefix
// convention.
//
// The handler is idempotent: a subsequent call is a no-op (marked=false,
// file_deleted=false). The cmd/atlas startup path mints the bootstrap
// fixed-token credential under bootstrap_consumed_at-tracked state; that
// consumption is independent of this slice's flag. This slice's flag is
// "has any user ever signed in?" — a strictly stronger signal that the
// platform is no longer in fresh-install mode.
func (s *Server) handleMarkFirstSignin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if s.platformStatus == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"install state not configured"}`))
		return
	}
	cred, ok := authctx.CredentialFromContext(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"missing credential"}`))
		return
	}
	if !cred.IsAdmin {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"admin credential required"}`))
		return
	}
	marked, err := s.platformStatus.MarkFirstSignin(r.Context(), time.Now().UTC())
	if err != nil {
		if errors.Is(err, platform.ErrWriteNotConfigured) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"install state write not configured"}`))
			return
		}
		s.installLogger().Warn("mark-first-signin write failed", slog.String("error", err.Error()))
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"mark first signin failed"}`))
		return
	}
	resp := markFirstSigninResponse{Marked: marked, FileDelete: false, RevokedCredentialIDs: []string{}}
	// Only the first flip cleans up here; the DB filter `WHERE
	// first_signin_at IS NULL` lets exactly one caller observe it.
	if marked {
		s.removeFirstInstallSecrets(r.Context(), &resp)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// signInCleanupTimeout bounds the role check and marker write a sign-in waits
// for, and separately the recovery-key scan it leaves running. Each revoke the
// scan leads to is bounded by the credential persister.
const signInCleanupTimeout = 5 * time.Second

// endFirstInstallOnSignIn runs after a web sign-in (password, invite or
// OIDC). Only an admin of the bootstrap tenant or a super admin ends the
// first-install state. It is best-effort: a failure is logged and never
// stops the sign-in. Every such sign-in repeats the whole sequence, so a
// part that failed, the marker already set or not, is done by the next one.
func (s *Server) endFirstInstallOnSignIn(ctx context.Context, userID, tenantID uuid.UUID) {
	if s.platformStatus == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInCleanupTimeout)
	defer cancel()
	ends, err := s.platformStatus.SignInEndsFirstInstall(ctx, userID, tenantID)
	if err != nil {
		s.installLogger().Warn("sign-in: first-install check failed", slog.String("error", err.Error()))
		return
	}
	if !ends {
		return
	}
	// The secrets stay while the marker is unset: they are still the way in.
	if _, err := s.platformStatus.MarkFirstSignin(ctx, time.Now().UTC()); err != nil {
		s.installLogger().Warn("sign-in: mark-first-signin write failed", slog.String("error", err.Error()))
		return
	}
	s.removeBootstrapTokenFile(&markFirstSigninResponse{})
	// The key scan reads every active key, so the sign-in does not wait for it.
	s.signInCleanup.Add(1)
	go func(ctx context.Context) {
		defer s.signInCleanup.Done()
		// Nothing above this goroutine recovers, unlike a request.
		defer func() {
			if p := recover(); p != nil {
				s.installLogger().Error("revoke of recovery keys on sign-in panicked",
					slog.Any("panic", p))
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, signInCleanupTimeout)
		defer cancel()
		s.revokeRecoveryKeysOnSignin(ctx, &markFirstSigninResponse{})
	}(context.WithoutCancel(ctx))
}

// removeFirstInstallSecrets deletes the bootstrap-token file and revokes the
// recovery keys. Both are no-ops once done. Errors are logged, not returned:
// the marker is already set.
func (s *Server) removeFirstInstallSecrets(ctx context.Context, resp *markFirstSigninResponse) {
	s.removeBootstrapTokenFile(resp)
	s.revokeRecoveryKeysOnSignin(ctx, resp)
}

func (s *Server) removeBootstrapTokenFile(resp *markFirstSigninResponse) {
	if s.bootstrapTokenPath != "" {
		if err := platform.DeleteBootstrapToken(s.bootstrapTokenPath, s.installLogger()); err != nil {
			s.installLogger().Warn("bootstrap-token delete failed", slog.String("error", err.Error()))
		} else {
			resp.FileDelete = true
		}
	}
}

// revokeRecoveryKeysOnSignin revokes the bootstrap-recovery keys
// reset-bootstrap minted, now that someone has signed in (#1892). It
// matches on the api_keys.purpose marker and the credential id, never on
// the bearer, so the env ATLAS_BOOTSTRAP_TOKEN key and every ordinary key
// are out of reach. The caller's own key is spared: it stays live until the
// next admin web sign-in (endFirstInstallOnSignIn) or until its TTL runs out.
// The HTTP API refuses API keys, so it opens no web session (#3375).
func (s *Server) revokeRecoveryKeysOnSignin(ctx context.Context, resp *markFirstSigninResponse) {
	if s.credStore == nil {
		return
	}
	cred, _ := authctx.CredentialFromContext(ctx)
	if cred.Purpose == credstore.PurposeBootstrapRecovery {
		resp.RecoveryKeyKept = true
		s.installLogger().Info("first sign-in used the recovery key; it stays live until it expires",
			slog.String("credential_id", cred.ID),
			slog.String("expires_at", cred.ExpiresAt().Format(time.RFC3339)))
	}
	revoked, err := s.credStore.RevokePurposeContext(ctx, credstore.PurposeBootstrapRecovery, cred.ID)
	if err != nil {
		s.installLogger().Warn("revoke of recovery keys on first sign-in failed",
			slog.String("error", err.Error()))
	}
	if revoked != nil {
		resp.RevokedCredentialIDs = revoked
	}
	if len(revoked) > 0 {
		s.installLogger().Info("first sign-in revoked recovery keys",
			slog.String("caller_credential_id", cred.ID),
			slog.Any("revoked_credential_ids", revoked))
	}
}

// installLogger returns a non-nil slog.Logger, falling back to the
// default when no logger has been attached.
func (s *Server) installLogger() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}
