// Package api wires the gRPC server: services, auth interceptor, panic
// recovery. cmd/atlas calls Run to start it.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jackc/pgx/v5/pgxpool"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/admin"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/connectorregistry"
	"github.com/mgoodric/security-atlas/internal/api/connectors"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/api/evidence"
	"github.com/mgoodric/security-atlas/internal/api/idemstore"
	"github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/artifact"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/moduleaccess"
	"github.com/mgoodric/security-atlas/internal/netguard"
	"github.com/mgoodric/security-atlas/internal/oscal"
	"github.com/mgoodric/security-atlas/internal/scim"
	sdk "github.com/mgoodric/security-atlas/pkg/sdk-go"
)

// Server bundles the gRPC server and its in-memory stores. The stores are
// unexported; callers reach them through purposeful methods (e.g.
// IssueBootstrapCredential) so the surface stays small as more services land.
type Server struct {
	// adminSvc is kept so AttachAPIKeyStore can hand it the store (#3245).
	adminSvc *admin.Service
	// moduleViews filters the combined views by module (#2173). Set by
	// httpHandler before the registrars run.
	moduleViews       *moduleaccess.Views
	GRPC              *grpc.Server
	credStore         *credstore.Store
	registry          schemaregistry.Registry
	idemStore         idemstore.Store
	connectorRegistry connectorregistry.Store
	dbPool            *pgxpool.Pool
	ingestService     *ingest.Service
	evidencePushRate  float64
	// evaluateRatePerMin is the per-principal limit on POST
	// /v1/controls/{id}/evaluate (#2479); 0 uses the controlstate default.
	evaluateRatePerMin int
	// needsAttentionWarnRows is the large-read warning threshold for
	// GET /v1/needs-attention (#2698); 0 uses the handler default.
	needsAttentionWarnRows int
	artifactStore          *artifact.Store
	// evidencePublisher is the slice-015 substrate. When non-nil the
	// push HTTP handler routes through JetStream; nil falls back to
	// direct Service.Process.
	evidencePublisher evidence.Publisher
	// Slice 034: DB-backed bearer-credential store. When wired, the HTTP
	// auth middleware falls through to it for tokens not known by the
	// in-memory credstore. Admin-credential HTTP routes (POST/GET/rotate/
	// revoke under /v1/admin/credentials) only mount when this is set.
	apikeyStore *apikeystore.Store
	// Slice 508: DB-backed SCIM provisioning credential store. When wired,
	// the inbound SCIM endpoints (/scim/v2/*) mount behind the SCIM auth
	// middleware, and the admin SCIM-credential routes
	// (/v1/admin/scim-credentials) mount. cmd/atlas wires it once at
	// startup with a BEARER_HASH_KEY-backed bearer.Hasher.
	scimCredStore *scim.CredentialStore
	inviteStore   *invites.Store
	passwordStore *localpassword.Store
	// Slice 034: user-facing auth routes (OIDC login/callback, local
	// login, logout). Only mounted when set.
	authHandler *authapi.Handler
	// Slice 035: OPA-backed authz engine + decision audit writer. The
	// HTTP authz middleware is attached in httpHandler when both are
	// non-nil. Unit servers can leave them unset to bypass authz; the
	// production binary wires them once at startup via AttachAuthz.
	authzEngine *authz.Engine
	authzAudit  *authz.AuditWriter
	// fallbackEngine decides gRPC calls when no engine is attached.
	fallbackEngine func() (*authz.Engine, error)
	// Slice 030: OSCAL export pipeline. When wired, the
	// POST /v1/audit-periods/{id}/oscal-export route is mounted. Unit
	// servers leave it nil (the export needs a running Python
	// oscal-bridge); the production binary wires it via AttachOscalExporter.
	oscalExporter *oscal.Exporter
	// Slice 072: build-time-injected version metadata callback. When
	// non-nil, GET /v1/version is mounted (public, no auth). cmd/atlas
	// wires it once at startup via Config.VersionFieldsFn (which is
	// `versionFields` from cmd/atlas/version.go).
	versionFieldsFn func() VersionFields
	// issuerPolicy is the deployment's OIDC issuer SSRF policy
	// (oidc.IssuerPolicyFromEnv, #2534), parsed once in New.
	// issuerPolicyErr holds a parse failure: RunHTTP and
	// HTTPHandlerForTests then refuse to serve, so every entry point that
	// builds the server fails closed on a bad value (#2549).
	issuerPolicy    netguard.Policy
	issuerPolicyErr error
	// Slice 073: platform_status reader/writer + bootstrap-token file
	// path. Wired by cmd/atlas; unit servers leave them nil and the
	// install-state routes 503.
	platformStatus     PlatformStatus
	platformResetter   PlatformResetter
	bootstrapTokenPath string
	// signInCleanup counts the recovery-key revokes sign-ins left running.
	signInCleanup sync.WaitGroup
	// Slice 073: structured logger for non-request-bound events
	// (bootstrap-token deletion is the first). Falls back to
	// slog.Default() when nil.
	logger *slog.Logger
	// Slice 121: opt-in Prometheus `/metrics` fallback handler. Mounted
	// only when ATLAS_METRICS_FALLBACK_ENABLE=true (AC-15). When nil,
	// GET /metrics returns 404 (default off — P0-A3). Auth-exempted via
	// the same pattern slice 092 used for /v1/version (AC-16).
	metricsHandler http.Handler
	// Slice 187: OAuth Authorization Server scaffolding (JWKS + OIDC
	// discovery + /oauth/* 501 stubs). Mounted only when cmd/atlas has
	// wired it via AttachOAuthHandler — unit servers that don't need
	// the AS surface leave it nil and the `.well-known/*` routes are
	// simply absent. See docs/adr/0003-oauth-authorization-server.md.
	oauthHandler *oauth.Handler
	// Slice 190: JWT validation middleware deps. When wired via
	// AttachJWTValidator, the HTTP server attaches the JWT middleware
	// BEFORE the legacy bearer middleware on /v1/* paths. The two
	// auth paths coexist during the slice 191 cutover window.
	// jwtSigner is the tokensign.Signer that verifies inbound JWTs;
	// jwtRevoked is the slice 190 revocation list; jwtIssuer +
	// jwtAudience tighten the claim check.
	jwtSigner   *tokensign.Signer
	jwtRevoked  *revocation.Store
	jwtIssuer   string
	jwtAudience string
	// jwtSuperAdmins re-reads super_admins for tokens carrying the
	// atlas:super_admin claim, so a demote drops the claim from live
	// tokens on their next request (#1850). Nil skips the re-check.
	jwtSuperAdmins superadmin.Checker

	// Slice 191 + 326: the migration URL originally surfaced in the
	// retired 410 deprecation responder's body. The slice 326
	// retirement removes the responder; the field is RESERVED for
	// future deprecation events (e.g. a v2 API cutover) so the
	// wiring path through cmd/atlas + ATLAS_OAUTH_DEPRECATION_URL
	// does not have to be rebuilt every time. Currently unread by
	// any handler — set via AttachDeprecationMigrationURL but not
	// consumed until a new deprecation responder is wired.
	deprecationMigrationURL string

	// Slice 192: BYPASSRLS pool used by GET /v1/me/tenants for
	// the bounded `SELECT id, name FROM tenants WHERE id = ANY(...)`
	// query keyed on the caller's verified JWT
	// `atlas:available_tenants[]` claim. P0-192-2 enforces the
	// query is bounded by the claim's tenant list — no full table
	// scan. Wired by cmd/atlas/main.go when DATABASE_URL is set;
	// nil for in-memory unit servers.
	authPool *pgxpool.Pool

	// background tracks work a handler starts and does not wait for, such
	// as the exception Activate/Revoke re-evaluation (#2688). RunHTTP
	// waits for it after the listener has shut down.
	background backgroundGroup
}

// AttachAuthPool wires the BYPASSRLS migrate-role pool used by the
// slice-192 GET /v1/me/tenants handler for tenant-name enrichment.
// Same pool already in use by slice 034's api-key auth path + slice
// 073's platform_status writer.
func (s *Server) AttachAuthPool(p *pgxpool.Pool) { s.authPool = p }

// AttachDeprecationMigrationURL wires the deprecation-event migration
// URL. cmd/atlas sets this from `ATLAS_OAUTH_DEPRECATION_URL` at
// startup. The slice 191 410-Gone responder that consumed this field
// was retired in slice 326; the wiring path is preserved as
// "reserved for future deprecation events" so the next API cutover
// can mount a new responder without re-plumbing config. Currently
// unread by any handler.
func (s *Server) AttachDeprecationMigrationURL(url string) {
	s.deprecationMigrationURL = url
}

// AttachOAuthHandler wires the slice-187 OAuth AS scaffolding (JWKS,
// OIDC discovery, /oauth/* 501 stubs). cmd/atlas constructs the handler
// once at startup with the filesystem keystore + configured issuer URL.
// Unit servers that don't need the AS endpoints leave it unset.
func (s *Server) AttachOAuthHandler(h *oauth.Handler) {
	s.oauthHandler = h
	s.wireAPIKeyExchange()
}

// wireAPIKeyExchange gives the token endpoint the key store once both are
// attached, in either order (#3223).
func (s *Server) wireAPIKeyExchange() {
	if s.oauthHandler != nil && s.apikeyStore != nil {
		s.oauthHandler.AttachAPIKeyExchanger(s.apikeyStore)
	}
}

// AttachJWTValidator wires the slice-190 JWT validation middleware
// dependencies. cmd/atlas constructs the signer + revocation store
// once at startup; when both are non-nil the HTTP server prepends
// the JWT middleware to the /v1/* chain ahead of the legacy bearer
// middleware. issuer + audience MUST match the OAuth AS's
// discovery-document values. Slice 191 retires the legacy path; in
// the meantime, both auth methods coexist (decision D3 in
// docs/audit-log/190-jwt-middleware-r2-decisions.md).
func (s *Server) AttachJWTValidator(signer *tokensign.Signer, revoked *revocation.Store, issuer, audience string) {
	s.jwtSigner = signer
	s.jwtRevoked = revoked
	s.jwtIssuer = issuer
	s.jwtAudience = audience
}

// AttachSuperAdminChecker wires the live super_admins re-check the JWT
// middleware applies to any token carrying atlas:super_admin (#1850).
// cmd/atlas wires it with the BYPASSRLS pool; unit and integration
// servers that leave it unset trust the claim as minted.
func (s *Server) AttachSuperAdminChecker(c superadmin.Checker) {
	s.jwtSuperAdmins = c
}

// AttachAuthz wires the slice-035 OPA engine + decision audit writer.
// cmd/atlas constructs them once at startup with the DB pool + a
// DBRolesResolver. Unit servers can leave them unset to bypass authz
// (matching the slice-013/014 attach pattern). Once attached, the HTTP
// authz middleware runs on every non-exempt request.
func (s *Server) AttachAuthz(engine *authz.Engine, audit *authz.AuditWriter) {
	s.authzEngine = engine
	s.authzAudit = audit
}

// AttachMetricsHandler wires the slice-121 Prometheus `/metrics` fallback
// handler. cmd/atlas constructs it from the otel.Init Result when
// ATLAS_METRICS_FALLBACK_ENABLE=true. Unit servers leave it nil — GET
// /metrics returns 404 (default off; opt-in per P0-A3).
func (s *Server) AttachMetricsHandler(h http.Handler) {
	s.metricsHandler = h
}

// AttachOscalExporter wires the slice-030 OSCAL export pipeline.
// cmd/atlas constructs the Exporter at startup with the DB pool, a gRPC
// client to the Python oscal-bridge, and a signer. Unit servers leave it
// unset — the export needs a running bridge. Once attached, the
// POST /v1/audit-periods/{id}/oscal-export route is mounted.
func (s *Server) AttachOscalExporter(exporter *oscal.Exporter) {
	s.oscalExporter = exporter
}

// IssueBootstrapCredential mints a credential for the supplied tenant and
// returns the bearer token. Tests use it to mint per-test bearers; the server
// itself issues no credential of its own. Production deployments call AdminCredentials.Issue
// from a separate admin client instead.
func (s *Server) IssueBootstrapCredential(tenantID string) (credstore.Credential, string, error) {
	return s.credStore.Issue(tenantID, "", nil, 0)
}

// IssueBootstrapAdminCredential mints an admin-flagged credential for the
// supplied tenant. Tests use it to drive the slice-014 schema registration
// flow (admin-only). Production deployments will graduate to a proper
// admin issuance path in a later slice.
func (s *Server) IssueBootstrapAdminCredential(tenantID string) (credstore.Credential, string, error) {
	return s.credStore.IssueAdmin(tenantID, 0)
}

// IssueBootstrapFixedAdminCredential mints an admin-flagged credential for
// tenantID whose bearer token is the caller-supplied deterministic token.
// Slice 037: the docker-compose self-host bundle's one-shot bootstrap
// container uses a pre-shared ATLAS_BOOTSTRAP_TOKEN to authenticate
// control-bundle uploads against the freshly started server.
func (s *Server) IssueBootstrapFixedAdminCredential(tenantID, token string) (credstore.Credential, error) {
	return s.credStore.IssueFixedAdmin(tenantID, token)
}

// IssueBootstrapApproverCredential mints an approver-flagged credential for
// the supplied tenant. Tests use it to drive the slice-018 FrameworkScope
// approval flow (approver-only). Production deployments will graduate to
// OPA-driven RBAC in slice 035.
func (s *Server) IssueBootstrapApproverCredential(tenantID string) (credstore.Credential, string, error) {
	return s.credStore.IssueApprover(tenantID, 0)
}

// IssueBootstrapOwnerCredential mints a credential carrying the supplied
// owner roles for tenantID. Slice 011 uses it to drive the manual-control
// attestation endpoint: the bearer must hold the control's `owner_role`
// to attest. Tests and (until slice 035) production owner-credential
// issuance go through here.
func (s *Server) IssueBootstrapOwnerCredential(tenantID string, roles []string) (credstore.Credential, string, error) {
	return s.credStore.IssueOwner(tenantID, roles, 0)
}

// RebindBearerUserIDForTests overrides the UserID field on the
// credential keyed by the supplied bearer plaintext. Slice 023
// integration tests use this to bind a bootstrap credential to a
// seeded users row id so the policy_acknowledgments composite FK
// passes. Slice 034's OIDC-callback path sets UserID at issue time
// from the IdP's `sub` claim; this hook bridges bootstrap creds (which
// default UserID to their own credential id) to seeded users rows for
// integration tests that don't run the OIDC dance.
func (s *Server) RebindBearerUserIDForTests(bearer, userID string) error {
	return s.credStore.RebindUserIDForTests(bearer, userID)
}

// Config groups the wiring inputs. Zero values yield a sane local setup.
type Config struct {
	RotationGrace time.Duration
	RegistrySeed  []schemaregistry.KindVersion
	// SchemaRegistry, when non-nil, replaces the default in-memory
	// registry with a DB-backed Service. The HTTP handler for slice 014
	// only mounts when this field is populated, so unit-only servers
	// keep the slice-003 IsRegistered surface.
	SchemaRegistry *schemaregistry.Service
	// IngestService, when non-nil, routes evidence pushes through the
	// slice-013 DB-backed ingestion stage (writes to evidence_records,
	// validates via schema registry, audits every attempt). When nil,
	// the slice-003 in-memory fallback runs — used by unit tests that
	// don't want a Postgres dependency.
	IngestService *ingest.Service
	// EvidencePushRate is the per-credential token-bucket replenish rate
	// for the slice-013 REST push endpoint. 0 disables rate limiting
	// (used by tests). Production defaults: 100 records/second.
	EvidencePushRate float64
	// EvaluateRatePerMin is how many manual evaluations one principal may
	// start per minute, per process (#2479). 0 uses
	// controlstate.DefaultEvaluateRatePerMin. cmd/atlas reads it from
	// ATLAS_EVALUATE_RATE_PER_MIN.
	EvaluateRatePerMin int
	// NeedsAttentionWarnRows is the row count past which one
	// GET /v1/needs-attention source read logs a warning (#2698). 0 uses
	// needsattention.DefaultWarnRows. cmd/atlas reads it from
	// ATLAS_NEEDS_ATTENTION_WARN_ROWS.
	NeedsAttentionWarnRows int
	// ArtifactStore, when non-nil, wires the slice-036 S3 artifact store
	// into the HTTP server. Routes POST /v1/artifacts:upload and
	// GET /v1/artifacts/{id} only mount when this is populated.
	// Unit-only servers leave it nil — the platform binary constructs
	// the Store with an S3 client and presigner pointed at the
	// configured bucket (MinIO locally, S3 in prod).
	ArtifactStore *artifact.Store
	// EvidencePublisher is the slice-015 JetStream substrate. When
	// non-nil the push HTTP handler routes pushes through the stream
	// and the platform binary runs a consumer that drains the stream
	// into the ledger. When nil, push falls back to direct
	// Service.Process — backwards compat for unit servers and for the
	// dev mode without NATS.
	EvidencePublisher evidence.Publisher
	// VersionFieldsFn is the slice-072 build-time-injected version
	// metadata callback. When non-nil, GET /v1/version is mounted —
	// public, no auth, no tenancy. cmd/atlas wires in
	// `versionFields` from cmd/atlas/version.go. Unit-only servers
	// leave it nil and the route is simply absent.
	VersionFieldsFn func() VersionFields
}

// New constructs the Server with its services and interceptors mounted.
func New(cfg Config) *Server {
	if cfg.RotationGrace == 0 {
		cfg.RotationGrace = time.Hour
	}
	if cfg.RegistrySeed == nil {
		cfg.RegistrySeed = schemaregistry.DefaultSeed()
	}

	cred := credstore.New(cfg.RotationGrace)
	var reg schemaregistry.Registry
	if cfg.SchemaRegistry != nil {
		reg = cfg.SchemaRegistry
	} else {
		reg = schemaregistry.New(cfg.RegistrySeed)
	}
	idem := idemstore.New()
	connReg := connectorregistry.New(nil)

	// Declared ahead of the interceptor, which reads srv.apikeyStore per
	// call: AttachAPIKeyStore runs after New returns (#3211).
	var srv *Server
	grpcServer := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			recoverInterceptor(),
			authInterceptor(cred, func() *apikeystore.Store { return srv.apikeyStore }),
			authorizeInterceptor(func() *Server { return srv }),
		),
		grpc.ChainStreamInterceptor(refuseStreams()),
	)
	evidencev1.RegisterEvidenceIngestServiceServer(grpcServer, evidence.New(cfg.IngestService, reg, idem))
	adminSvc := admin.New(cred)
	adminv1.RegisterAdminCredentialsServiceServer(grpcServer, adminSvc)
	connectorsv1.RegisterConnectorRegistryServiceServer(grpcServer, connectors.New(connReg))

	srv = &Server{
		GRPC:                   grpcServer,
		credStore:              cred,
		registry:               reg,
		idemStore:              idem,
		connectorRegistry:      connReg,
		ingestService:          cfg.IngestService,
		evidencePushRate:       cfg.EvidencePushRate,
		evaluateRatePerMin:     cfg.EvaluateRatePerMin,
		needsAttentionWarnRows: cfg.NeedsAttentionWarnRows,
		artifactStore:          cfg.ArtifactStore,
		evidencePublisher:      cfg.EvidencePublisher,
		versionFieldsFn:        cfg.VersionFieldsFn,
		adminSvc:               adminSvc,
	}
	srv.fallbackEngine = sync.OnceValues(func() (*authz.Engine, error) {
		return authz.NewEngine(context.Background(), attachedRoles{srv})
	})
	srv.issuerPolicy, srv.issuerPolicyErr = oidc.IssuerPolicyFromEnv()
	// #2121: the ResetBootstrap RPC runs the reset-bootstrap endpoint's
	// code; it reads platformResetter and bootstrapTokenPath at call time,
	// so the Attach calls cmd/atlas makes after New still take effect.
	adminSvc.SetBootstrapResetter(grpcBootstrapResetter{s: srv})
	return srv
}

// AttachEvidencePublisher wires the slice-015 substrate after Server
// construction. The platform binary builds the JetStreamPublisher with
// its Conn and calls this once at startup. Unit servers don't need to
// call it.
func (s *Server) AttachEvidencePublisher(pub evidence.Publisher) {
	s.evidencePublisher = pub
}

// AttachArtifactStore wires the slice-036 artifact store after Server
// construction. The platform binary builds the store with its S3 client
// + presigner + bucket and calls this once at startup. Unit servers
// don't need to call it.
func (s *Server) AttachArtifactStore(store *artifact.Store) {
	s.artifactStore = store
}

// AttachAPIKeyStore wires the slice-034 DB-backed bearer credential store.
// The gRPC auth interceptor uses it as a fallback for tokens not known by
// the in-memory credstore (as does the HTTP auth middleware, which only
// tests mount), and the gRPC admin service reads and changes keys through
// it (#3245); the admin-credential HTTP routes
// (POST/GET/rotate/revoke under /v1/admin/credentials) only mount when
// this is set. cmd/atlas wires it once at startup with a BEARER_HASH_KEY-
// backed bearer.Hasher. It also becomes the in-memory credstore's user
// gate, so a key owned by a deactivated user is refused (#1915).
func (s *Server) AttachAPIKeyStore(store *apikeystore.Store) {
	s.apikeyStore = store
	if store != nil && s.credStore != nil {
		s.credStore.SetUserGate(store)
	}
	if s.adminSvc != nil {
		s.adminSvc.SetAPIKeyStore(store)
	}
	s.wireAPIKeyExchange()
}

// AttachCredstorePersistence wires a durability backend into the
// credential store and rehydrates it (OE-435, chaos gap G-1): credentials
// issued via the AdminCredentials service persist to api_keys and survive
// a process restart. Returns the number of credentials loaded. cmd/atlas
// wires it once at startup, AFTER the bootstrap issuance block — bootstrap
// credentials are re-minted from the environment each boot and stay
// memory-only by design. Unit servers leave it unattached and keep the
// pure in-memory behavior.
func (s *Server) AttachCredstorePersistence(p credstore.Persister) (int, error) {
	return s.credStore.AttachPersistence(p)
}

// AttachSCIM wires the slice-508 SCIM provisioning credential store. When set,
// the inbound /scim/v2/* endpoints mount behind the SCIM auth middleware and
// the admin /v1/admin/scim-credentials issuance/revocation routes mount.
// cmd/atlas wires it once at startup with a BEARER_HASH_KEY-backed
// bearer.Hasher + the BYPASSRLS authPool (for the lookup-by-hash auth path).
func (s *Server) AttachSCIM(store *scim.CredentialStore) {
	s.scimCredStore = store
}

// AttachLocalPasswords wires password change and reset (#3226):
// POST /v1/me/password, POST /v1/admin/users/{id}/password-reset and
// POST /auth/local/reset.
func (s *Server) AttachLocalPasswords(store *localpassword.Store) {
	s.passwordStore = store
}

// AttachInvites wires local invites (#3225). The admin invite routes, and the
// accept route when the auth handler is set, mount only when this is set.
// cmd/atlas builds the store with the BEARER_HASH_KEY hasher.
func (s *Server) AttachInvites(store *invites.Store) {
	s.inviteStore = store
}

// AttachAuthHandler wires the slice-034 user-facing auth routes. The
// /auth/* routes (OIDC login/callback, local login, logout) only mount
// when this is set. cmd/atlas wires it once at startup with the OIDC
// authenticator, users store, and sessions store. It also hands h the
// sign-in hook that ends the first-install state.
func (s *Server) AttachAuthHandler(h *authapi.Handler) {
	s.authHandler = h
	h.AttachSignInHook(s.endFirstInstallOnSignIn)
}

// ShutdownTimeout bounds how long the gRPC and HTTP servers drain in-flight
// work once their context is canceled. Past it, gRPC hard-stops and HTTP
// returns with handlers still running, so a stuck stream or request cannot
// keep the process from exiting for its supervisor to restart (#2805).
const ShutdownTimeout = 5 * time.Second

// Run starts the gRPC server on addr (e.g., ":50051") and blocks until ctx
// is canceled, at which point it gracefully stops, hard-stopping after
// ShutdownTimeout.
func (s *Server) Run(ctx context.Context, addr string) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("api: listen %s: %w", addr, err)
	}
	return s.serveGRPC(ctx, lis, ShutdownTimeout)
}

// serveGRPC serves on lis until ctx is canceled, then drains for at most
// timeout. GracefulStop waits for every open stream to finish, so a
// long-lived or stuck one would block it forever; Stop closes them.
func (s *Server) serveGRPC(ctx context.Context, lis net.Listener, timeout time.Duration) error {
	errCh := make(chan error, 1)
	go func() { errCh <- s.GRPC.Serve(lis) }()

	select {
	case <-ctx.Done():
		stopped := make(chan struct{})
		go func() {
			s.GRPC.GracefulStop()
			close(stopped)
		}()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-stopped:
		case <-timer.C:
			s.GRPC.Stop()
			<-stopped
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// authInterceptor extracts the bearer token from `authorization` metadata,
// resolves it with authenticateBearer, and attaches the credential to
// context. Missing/empty/malformed/revoked tokens return Unauthenticated; a
// lookup that fails returns Unavailable, which the Go SDK retries. apikeys
// is called per request and may return nil.
// AdminCredentials.Issue is allowed under a bootstrap path (mock).
//
// An ICS feed token (credstore.Credential.CalendarOnly) is refused as
// Unauthenticated on every RPC (#2477): it may only fetch the feed, so it
// is no bearer for ConnectorRegistry, evidence ingest or the admin
// services, whatever an RPC's own kind check would say.
//
// A policy-sync key (credstore.Credential.PolicySyncOnly) is refused as
// PermissionDenied on every RPC (#2849): it authenticates, but may only
// sync policies, and no RPC does that.
func authInterceptor(store *credstore.Store, apikeys func() *apikeystore.Store) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		token, err := extractBearer(ctx)
		if err != nil {
			return nil, err
		}
		cred, err := authenticateBearer(ctx, store, apikeys(), token)
		if err != nil {
			if errors.Is(err, credstore.ErrUnknownKey) {
				return nil, status.Error(codes.Unauthenticated, "invalid or revoked bearer token")
			}
			// The caller is unauthenticated: the detail goes to the log only.
			slog.ErrorContext(ctx, "grpc auth: credential lookup failed", "method", info.FullMethod, "error", err)
			return nil, status.Error(codes.Unavailable, "authenticate: credential lookup failed")
		}
		if cred.CalendarOnly() || cred.PolicySyncOnly() || cred.ExchangeOnly() {
			logRefusal(ctx, info.FullMethod, cred)
		}
		if cred.CalendarOnly() {
			return nil, status.Error(codes.Unauthenticated, "calendar feed tokens cannot call the API")
		}
		if cred.PolicySyncOnly() {
			return nil, status.Error(codes.PermissionDenied, "a policy-sync key may only sync policies")
		}
		if cred.ExchangeOnly() {
			return nil, status.Error(codes.PermissionDenied, "exchange a personal API key for an access token at /oauth/token")
		}
		ctx = authctx.WithCredential(ctx, cred)
		return handler(ctx, req)
	}
}

func extractBearer(ctx context.Context) (string, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "missing metadata")
	}
	auth := md.Get(sdk.MetadataAuthorization)
	if len(auth) == 0 {
		return "", status.Error(codes.Unauthenticated, "missing authorization metadata")
	}
	parts := strings.SplitN(strings.TrimSpace(auth[0]), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return "", status.Error(codes.Unauthenticated, "authorization must be `Bearer <token>`")
	}
	tok := strings.TrimSpace(parts[1])
	if tok == "" {
		return "", status.Error(codes.Unauthenticated, "authorization must be `Bearer <token>`")
	}
	return tok, nil
}

// recoverInterceptor turns handler panics into codes.Internal so the
// server doesn't crash on bad metadata or nil deref. The panic value and
// stack go to the log only.
func recoverInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				attrs := []any{"method", info.FullMethod, "panic", fmt.Sprint(r), "stack", string(debug.Stack())}
				if id := grpcRequestID(ctx); id != "" {
					attrs = append(attrs, "request_id", id)
				}
				slog.ErrorContext(ctx, "grpc handler panic", attrs...)
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

// grpcRequestID returns the request ID on the context, else the caller's
// x-request-id metadata if it is a UUID, else "". The metadata is read
// before authentication, so nothing else from it reaches the log.
func grpcRequestID(ctx context.Context) string {
	if id := requestidmw.RequestIDFromContext(ctx); id != "" {
		return id
	}
	for _, v := range metadata.ValueFromIncomingContext(ctx, requestidmw.HeaderName) {
		if id, err := uuid.Parse(v); err == nil {
			return id.String()
		}
	}
	return ""
}
