// Package main is the security-atlas platform server entrypoint.
//
// Hosts the gRPC server (Evidence + Admin + Connectors) and an HTTP server
// (anchors + frameworks API). Both share the in-memory credentials store;
// the HTTP server additionally needs a Postgres pool to back the catalog
// queries. Both listeners stop on SIGINT/SIGTERM via a common context.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api"
	authapi "github.com/mgoodric/security-atlas/internal/api/auth"
	controlstateapi "github.com/mgoodric/security-atlas/internal/api/controlstate"
	"github.com/mgoodric/security-atlas/internal/api/needsattention"
	oauthapi "github.com/mgoodric/security-atlas/internal/api/oauth"
	"github.com/mgoodric/security-atlas/internal/api/schemaregistry"
	"github.com/mgoodric/security-atlas/internal/artifact"
	"github.com/mgoodric/security-atlas/internal/audit/auditor"
	auditsink "github.com/mgoodric/security-atlas/internal/audit/sink"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/auth/bearer"
	"github.com/mgoodric/security-atlas/internal/auth/grouprole"
	"github.com/mgoodric/security-atlas/internal/auth/invites"
	"github.com/mgoodric/security-atlas/internal/auth/keystore"
	"github.com/mgoodric/security-atlas/internal/auth/keystore/fsstore"
	"github.com/mgoodric/security-atlas/internal/auth/localpassword"
	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
	"github.com/mgoodric/security-atlas/internal/auth/oauthcode"
	"github.com/mgoodric/security-atlas/internal/auth/oidc"
	"github.com/mgoodric/security-atlas/internal/auth/revocation"
	"github.com/mgoodric/security-atlas/internal/auth/sessions"
	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
	"github.com/mgoodric/security-atlas/internal/auth/tokensign"
	"github.com/mgoodric/security-atlas/internal/auth/users"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/backup"
	metricscatalog "github.com/mgoodric/security-atlas/internal/catalog/metrics"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/decision"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/evidence/ingest"
	"github.com/mgoodric/security-atlas/internal/evidence/streambuf"
	"github.com/mgoodric/security-atlas/internal/exception"
	"github.com/mgoodric/security-atlas/internal/featureflag"
	"github.com/mgoodric/security-atlas/internal/freshnessdrift"
	metricseval "github.com/mgoodric/security-atlas/internal/metrics/eval"
	metricsscheduler "github.com/mgoodric/security-atlas/internal/metrics/scheduler"
	"github.com/mgoodric/security-atlas/internal/moduleaccess"
	notifyemail "github.com/mgoodric/security-atlas/internal/notify/email"
	notifyscheduler "github.com/mgoodric/security-atlas/internal/notify/scheduler"
	notifyslack "github.com/mgoodric/security-atlas/internal/notify/slack"
	notifywebhook "github.com/mgoodric/security-atlas/internal/notify/webhook"
	atlasotel "github.com/mgoodric/security-atlas/internal/observability/otel"
	"github.com/mgoodric/security-atlas/internal/oscal"
	"github.com/mgoodric/security-atlas/internal/pdfrender"
	"github.com/mgoodric/security-atlas/internal/personnelsecurity"
	"github.com/mgoodric/security-atlas/internal/platform"
	"github.com/mgoodric/security-atlas/internal/risk"
	"github.com/mgoodric/security-atlas/internal/scim"
	"github.com/mgoodric/security-atlas/internal/securityawareness"
	stalenesssched "github.com/mgoodric/security-atlas/internal/staleness"
)

const (
	defaultGRPCAddr = ":50051"
	defaultHTTPAddr = ":8080"
)

func main() {
	// Honor --version / -v before any other startup work. Keeps the server
	// quiet when invoked by a package manager probing for the version (e.g.
	// `apt-get --version` style smoke tests, install-script self-tests).
	for _, a := range os.Args[1:] {
		if a == "--version" || a == "-v" || a == "version" {
			fmt.Println(versionInfo())
			return
		}
	}

	// Slice 466 (AC-1): parse TRUSTED_PROXY_CIDRS (or the deprecated
	// TRUST_FORWARDED_HEADERS alias) into the validated trusted-proxy set
	// BEFORE serving any request. A malformed CIDR fails loud here rather
	// than silently per-request. Empty/unset ⇒ direct peer IP (fail-safe).
	if deprecated, err := authapi.InitTrustedProxiesFromEnv(); err != nil {
		fmt.Fprintf(os.Stderr, "atlas: trusted-proxy config: %v\n", err)
		os.Exit(1)
	} else if deprecated {
		// #2047: trust-any-proxy lets every client choose its own per-IP
		// rate-limit key, so the warning says that, not just "deprecated".
		fmt.Fprintln(os.Stderr, "atlas: WARNING — TRUST_FORWARDED_HEADERS=1 is deprecated and UNSAFE; "+
			"it is mapped to TRUSTED_PROXY_CIDRS=0.0.0.0/0,::/0 (trust any proxy), so any client "+
			"can set X-Forwarded-For to choose the IP recorded on its session and the key of every "+
			"per-IP rate limit (login, OAuth client auth, demo seed). "+
			"Set TRUSTED_PROXY_CIDRS to the specific CIDR(s) your reverse proxy connects from "+
			"and remove TRUST_FORWARDED_HEADERS. See deploy/docker/.env.example.")
	}

	// #3247: a public URL that is not one gives broken links with no other
	// sign, so refuse to start.
	publicURL, publicURLWarning, err := resolvePublicURL(
		os.Getenv("ATLAS_PUBLIC_BASE_URL"), os.Getenv("ATLAS_PUBLIC_BASE_URL_DEFAULT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
		os.Exit(1)
	}
	if publicURLWarning != "" {
		fmt.Fprintln(os.Stderr, "atlas: WARNING — "+publicURLWarning)
	}
	// The notification channels read this variable themselves.
	if err := os.Setenv("ATLAS_PUBLIC_BASE_URL", publicURL); err != nil {
		fmt.Fprintf(os.Stderr, "atlas: set ATLAS_PUBLIC_BASE_URL: %v\n", err)
		os.Exit(1)
	}

	grpcAddr := envOr("ATLAS_GRPC_ADDR", defaultGRPCAddr)
	httpAddr := envOr("ATLAS_HTTP_ADDR", defaultHTTPAddr)
	dbURL, err := appDSN(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
		os.Exit(1)
	}

	// Slice 121 (AC-1/2/3/4): wire the OTel SDK BEFORE the pgx pool so
	// otelpgx's tracer (installed at pool creation) writes to the
	// configured TracerProvider. When OTEL_EXPORTER_OTLP_ENDPOINT is
	// unset, Init returns a no-op tuple: every downstream call site is
	// safe; OTel pays zero cost. Build-time facts (git SHA, deployment
	// environment) come from cmd/atlas's version metadata + the
	// ATLAS_DEPLOYMENT_ENVIRONMENT env-var (a single atlas-specific knob
	// because deployment.environment.name is a fact the binary cannot
	// auto-detect — not configuration).
	otelLogger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	otelInitCtx, otelInitCancel := context.WithTimeout(context.Background(), 10*time.Second)
	otelResult, otelErr := atlasotel.Init(otelInitCtx, atlasotel.Options{
		ServiceVersion: versionFields().Commit,
		Environment:    os.Getenv("ATLAS_DEPLOYMENT_ENVIRONMENT"),
		Logger:         otelLogger,
	})
	otelInitCancel()
	if otelErr != nil {
		fmt.Fprintf(os.Stderr, "atlas: opentelemetry init: %v\n", otelErr)
		os.Exit(1)
	}
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		if err := otelResult.Shutdown(shutCtx); err != nil {
			fmt.Fprintf(os.Stderr, "atlas: opentelemetry shutdown: %v\n", err)
		}
	}()

	// Slice 121 (AC-14): Go runtime metrics. Non-fatal — if it fails,
	// log and continue; the platform still serves traffic, just without
	// the {goroutines, GC, heap, ...} time series.
	if rmErr := atlasotel.StartRuntimeMetrics(); rmErr != nil {
		fmt.Fprintf(os.Stderr, "atlas: opentelemetry runtime metrics: %v\n", rmErr)
	}

	// Slice 034: BEARER_HASH_KEY is mandatory. Without it the server cannot
	// authenticate DB-backed API keys (api_keys.token_hash is HMAC-SHA256
	// keyed with this secret). Refuse-to-boot per docs/adr/0002.
	bearerHashKey, err := bearer.LoadHashKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
		os.Exit(1)
	}

	// The schema registry needs a pool to back its DB store. Construct
	// the pool first; if it succeeds, build the DB-backed registry and
	// hand it to api.New. If no DATABASE_URL is set, fall back to the
	// in-memory registry (slice-003 surface only — no HTTP endpoints).
	ctxBoot, cancelBoot := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelBoot()

	var schemaSvc *schemaregistry.Service
	var pool *pgxpool.Pool
	if dbURL != "" {
		p, err := atlasotel.NewTracedPool(ctxBoot, dbURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: pgxpool.New: %v\n", err)
			os.Exit(1)
		}
		pool = p
		schemaSvc = schemaregistry.NewService(pool)
	}

	// Slice 126: external audit-log sink. Opt-in via
	// ATLAS_AUDIT_SINK_PATH; no-op when unset. When active, every
	// per-domain audit-log INSERT fans out to a JSONL file with HMAC
	// integrity. Fail-fast if the HMAC key is missing or too short.
	// Pool is the SAME pool the in-app writers use, so fallback rows
	// land in the same database under the caller's tenant. When pool
	// is nil (no DATABASE_URL — slice-003 in-memory fallback mode),
	// the sink still constructs but skips the fallback-table write
	// (PoolForTenant is nil-tolerated by writeFailureRow).
	auditSinkLogger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var sinkPool auditsink.PoolForTenant
	if pool != nil {
		sinkPool = auditsink.PoolFromPgx(pool)
	}
	auditSink, auditSinkErr := auditsink.New(auditsink.Options{
		Logger:        auditSinkLogger,
		PoolForTenant: sinkPool,
	})
	if auditSinkErr != nil {
		fmt.Fprintf(os.Stderr, "atlas: audit-sink init: %v\n", auditSinkErr)
		os.Exit(1)
	}
	auditsink.SetDefault(auditSink)
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		if err := auditSink.Shutdown(shutCtx); err != nil {
			fmt.Fprintf(os.Stderr, "atlas: audit-sink shutdown: %v\n", err)
		}
	}()

	// Slice 013: wire the DB-backed ingestion stage when both the
	// schema registry and the pool are available. Without them the
	// server runs in the slice-003 in-memory fallback mode (gRPC only,
	// no ledger writes).
	var ingestSvc *ingest.Service
	if pool != nil && schemaSvc != nil {
		ingestSvc = ingest.New(pool, schemaSvc)
	}

	// Slice 015: if NATS_URL is set, open a JetStream connection and wire
	// the substrate. The push handler then publishes to the stream and
	// the consumer drains it into the ledger via ingestSvc. Without
	// NATS_URL, the platform runs in dev mode where push goes
	// straight to Service.Process (slice 013's path).
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	pdfrender.WarnIgnoredSettings(logger)
	var streamConn *streambuf.Conn
	var streamPub *streambuf.JetStreamPublisher
	var streamConsumer *streambuf.Consumer
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" && ingestSvc != nil {
		bootCtx, bootCancel := context.WithTimeout(context.Background(), 10*time.Second)
		conn, err := streambuf.Open(bootCtx, streambuf.Config{
			URL:    natsURL,
			Logger: logger,
		})
		bootCancel()
		if err != nil {
			// Streaming substrate must not silently fail. AC-2 / AC-3
			// require this path when operators have configured NATS.
			fmt.Fprintf(os.Stderr, "atlas: streambuf.Open: %v\n", err)
			os.Exit(1)
		}
		streamConn = conn
		streamPub = streambuf.NewJetStreamPublisher(conn)
		streamConsumer = streambuf.NewConsumer(conn, ingestSvc)
		fmt.Fprintf(os.Stderr, "atlas: NATS JetStream substrate ready (slice 015)\n")
	}

	// Slice 012: the evaluation-stage background job (AC-2). The
	// IngestSubscriber binds a SECOND durable JetStream consumer to the
	// same evidence-ingest stream slice 015 created -- it reacts to each
	// ingested record by re-evaluating the affected control. It is
	// independent of slice 015's ledger-writer consumer (two durable
	// consumers on a Limits-retention stream each get every message). Only
	// wired when NATS + the DB pool are both available.
	var evalSubscriber *eval.IngestSubscriber
	if streamConn != nil && pool != nil {
		evalSubscriber = eval.NewIngestSubscriber(
			streamConn.Stream(),
			streamConn.Cfg().Subject,
			eval.NewEngineFactory(pool),
			logger,
		)
		fmt.Fprintf(os.Stderr, "atlas: evaluation ingest subscriber ready (slice 012)\n")
	}

	// Slice 016: the freshness + drift read-model refresh background job
	// (AC-4). RefreshSubscriber binds a THIRD durable JetStream consumer to
	// the evidence-ingest stream -- it reacts to each ingested record by
	// refreshing the affected tenant's freshness + drift read models. It is
	// independent of slice 015's ledger-writer consumer and slice 012's
	// evaluation consumer (three durable consumers on a Limits-retention
	// stream each get every message). Only wired when NATS + the DB pool are
	// both available.
	var freshnessDriftSubscriber *freshnessdrift.RefreshSubscriber
	if streamConn != nil && pool != nil {
		freshnessDriftSubscriber = freshnessdrift.NewRefreshSubscriber(
			streamConn.Stream(),
			streamConn.Cfg().Subject,
			freshnessdrift.NewRefresherFactory(pool),
			logger,
		)
		fmt.Fprintf(os.Stderr, "atlas: freshness/drift refresh subscriber ready (slice 016)\n")
	}

	// Slice 020: the residual subscriber binds a FOURTH durable JetStream
	// consumer to the same evidence-ingest stream. On every ingested record
	// it recomputes residual risk for every risk linked to the affected
	// control. It re-evaluates each control from the ledger first (the
	// EvaluateControl-first race fix), so a just-ingested record is reflected
	// even before slice 012's own subscriber writes the new evaluation row.
	// Only wired when NATS + the DB pool are both available.
	var residualSubscriber *risk.ResidualSubscriber
	if streamConn != nil && pool != nil {
		residualSubscriber = risk.NewResidualSubscriber(
			streamConn.Stream(),
			streamConn.Cfg().Subject,
			pool,
			logger,
		)
		fmt.Fprintf(os.Stderr, "atlas: risk residual subscriber ready (slice 020)\n")
	}

	// OE-661: the personnel-security worker-event subscriber binds another
	// durable JetStream consumer to the same evidence-ingest stream. On every
	// hris.worker_lifecycle.v1 record it creates the joiner/leaver checklist
	// via personnelsecurity.Store.HandleWorkerEvent (idempotent per
	// tenant+source+source-event-id), so HRIS events flowing through the
	// Rippling/BambooHR connector path open onboarding/offboarding checklists
	// without manual entry. Only wired when NATS + the DB pool are both
	// available.
	var personnelSubscriber *personnelsecurity.WorkerEventSubscriber
	if streamConn != nil && pool != nil {
		personnelSubscriber = personnelsecurity.NewWorkerEventSubscriber(
			streamConn.Stream(),
			streamConn.Cfg().Subject,
			personnelsecurity.NewStore(pool).WithIngest(ingestSvc),
			logger,
		)
		fmt.Fprintf(os.Stderr, "atlas: personnel security worker-event subscriber ready (OE-661)\n")
	}

	cfg := api.Config{
		SchemaRegistry:   schemaSvc,
		IngestService:    ingestSvc,
		EvidencePushRate: 100, // 100 records/sec default per EVIDENCE_SDK §4.6
		// Slice 072: wire the build-time-injected version metadata
		// callback into the HTTP server. Mounts GET /v1/version as a
		// public, no-auth metadata endpoint (see api.NewVersionHandler
		// for the documented intent).
		VersionFieldsFn: versionFields,
		// #2479: per-principal limit on POST /v1/controls/{id}/evaluate.
		EvaluateRatePerMin: positiveIntEnv(logger, "ATLAS_EVALUATE_RATE_PER_MIN", controlstateapi.DefaultEvaluateRatePerMin),
		// #2698: warn when one needs-attention source read passes this
		// many rows, the size #2555 D1 says to revisit the uncapped reads.
		NeedsAttentionWarnRows: positiveIntEnv(logger, "ATLAS_NEEDS_ATTENTION_WARN_ROWS", needsattention.DefaultWarnRows),
	}
	if streamPub != nil {
		cfg.EvidencePublisher = streamPub
	}
	cfg.ArtifactStore = buildArtifactStore(pool)
	srv := api.New(cfg)

	// Slice 121 (AC-15/16): wire the opt-in Prometheus `/metrics` fallback
	// when atlasotel.Init produced a non-nil handler (driven by
	// ATLAS_METRICS_FALLBACK_ENABLE=true). When nil (default off —
	// P0-A3), the route stays absent and GET /metrics returns 404.
	if otelResult.PrometheusHandler != nil {
		srv.AttachMetricsHandler(otelResult.PrometheusHandler)
	}

	// Slice 209 — local-credential AS plumbing. These are populated inside
	// the OAuth block below (when the signer + DB-backed user resolver are
	// constructed) and consumed by the auth-handler attach further down.
	// Nil when ATLAS_ISSUER_URL is unset OR pool is nil; authapi.New takes
	// the nil-fallback in that case (LocalLogin returns no token field —
	// pre-slice-209 behavior preserved for OAuth-disabled deploys).
	var localAuthSigner *tokensign.Signer
	var localAuthResolver oauthapi.UserResolver
	var localAuthIssuer string

	// Slice 187: OAuth Authorization Server scaffolding. Open the
	// filesystem-backed keystore (which generates a fresh ES256 keypair
	// on first boot, or rehydrates the existing keypair on subsequent
	// boots), construct the OIDC discovery handler with the configured
	// external issuer URL, and attach to the server. JWKS + discovery
	// are bearer/authz-exempt per RFC 8414 §3; see
	// docs/adr/0003-oauth-authorization-server.md.
	//
	// Slice 188 extends this block: when the DB pool is wired AND the
	// issuer URL is set, the OAuth handler also gets a TokenEndpoint
	// that lights up `POST /oauth/token` with client_credentials +
	// token-exchange grants. The TokenEndpoint pulls oauth_clients
	// rows for authentication and writes oauth_token_exchanges audit
	// rows on every successful exchange.
	if issuer := os.Getenv("ATLAS_ISSUER_URL"); issuer != "" {
		ks, err := fsstore.Open(fsstore.ResolvePath(""))
		if err != nil {
			logger.Error("atlas: open OAuth keystore", "err", err)
			os.Exit(1)
		}
		oauthHandler := oauthapi.New(ks, oauthapi.Config{Issuer: issuer})

		// Slice 188: wire the token endpoint when the DB pool exists.
		// The unit / in-memory cmd/atlas paths (no DATABASE_URL) leave
		// the token endpoint absent; `/oauth/token` returns the slice
		// 187 501-stub response in that mode.
		if pool != nil {
			signer := tokensign.New(ks)
			clients := oauthclient.New(pool)
			ratePerMin := oauthapi.DefaultTokenRatePerMin
			if env := os.Getenv("ATLAS_OAUTH_TOKEN_RATE_PER_MIN"); env != "" {
				if v, err := strconv.Atoi(env); err == nil && v > 0 {
					ratePerMin = v
				}
			}
			ep := oauthapi.NewTokenEndpoint(signer, clients, oauthapi.TokenEndpointConfig{
				Issuer:        issuer,
				AuditPool:     pool,
				RatePerMinute: ratePerMin,
				ClientIP:      authapi.ClientIP,
			})
			oauthHandler.AttachTokenEndpoint(ep)
			logger.Info("atlas: OAuth token endpoint wired",
				"rate_per_min", ratePerMin)

			// Slice 189: wire the authorize endpoint + auth-code store.
			// The authorize handler resolves the user's identity from
			// the slice-034 sessions store + user_roles via the DB
			// resolver. The token endpoint dispatches
			// `grant_type=authorization_code` to the same store for
			// one-shot redemption.
			codeStore := oauthcode.New(pool)
			ep.AttachAuthCodeStore(codeStore)
			// Slice 192: pass the BYPASSRLS authPool to the resolver
			// so it can enumerate the OIDC subject's tenant
			// memberships across the `users` table (the cross-tenant
			// lookup that powers the tenant-switcher's
			// available_tenants[] claim). When DATABASE_URL is unset
			// the resolver falls back to the slice-189 single-tenant
			// snapshot.
			//
			// The authPool wired here is constructed locally because
			// the apikey-path authPool (declared at line ~521) is
			// scoped inside a sibling `if pool != nil` block that
			// runs AFTER this one. Both initialisations open the
			// same migrate-role connection (DATABASE_URL ->
			// BYPASSRLS) — duplicating the pool is acceptable
			// because pgxpool gives each its own connection slot;
			// future refactor can hoist them into a single
			// initialisation higher in this function.
			var resolverAuthPool *pgxpool.Pool
			if migURL := os.Getenv("DATABASE_URL"); migURL != "" {
				apCtx, apCancel := context.WithTimeout(context.Background(), 10*time.Second)
				ap, err := atlasotel.NewTracedPool(apCtx, migURL)
				apCancel()
				if err == nil {
					resolverAuthPool = ap
					defer ap.Close()
				}
			}
			localAuthResolver = oauthapi.NewDBUserResolverWithAuthPool(pool, resolverAuthPool)

			// #1850: one live super_admins re-check, on the same
			// BYPASSRLS pool the resolver uses to set the claim, for
			// every path that would otherwise carry a stale claim:
			// token exchange, device-code approval, /oauth/introspect
			// (#1870), and the JWT middleware (which drops the claim
			// from a demoted user's live tokens). A nil pool fails
			// closed.
			superAdmins := superadmin.NewDBChecker(resolverAuthPool)
			ep.AttachSuperAdminChecker(superAdmins)
			srv.AttachSuperAdminChecker(superAdmins)
			authorizeCfg := oauthapi.AuthorizeEndpointConfig{
				Codes:    codeStore,
				Clients:  clients,
				Sessions: sessions.NewStore(pool, 0),
				Users:    localAuthResolver,
				Issuer:   issuer,
			}
			// #1761: on a single-tenant install /oauth/authorize may omit
			// tenant_id. The lookup needs the BYPASSRLS pool.
			if resolverAuthPool != nil {
				authorizeCfg.ImplicitTenant = authapi.PoolImplicitTenantResolver{Q: resolverAuthPool}.ImplicitTenant
			}
			authorizeEP := oauthapi.NewAuthorizeEndpoint(authorizeCfg)
			oauthHandler.AttachAuthorizeEndpoint(authorizeEP)
			logger.Info("atlas: OAuth authorize endpoint wired",
				"pkce_methods", "S256")

			// Slice 209 — capture the signer + resolver + issuer so the
			// auth handler attached further below can mint atlas_jwt on
			// successful /auth/local/login. Mirrors the OAuth
			// code-redemption path's claim shape exactly.
			localAuthSigner = signer
			localAuthIssuer = issuer

			// Slice 189 AC-40: start the auth-code sweeper goroutine.
			// DELETEs expired codes every 5 minutes (1-hour grace beyond
			// the 60s TTL avoids races with in-flight redemptions).
			sweepCtx, sweepCancel := context.WithCancel(context.Background())
			go runAuthCodeSweeper(sweepCtx, codeStore, logger)
			// The sweeper goroutine never returns under normal
			// operation; sweepCancel is invoked at process shutdown
			// (handled by the parent process lifecycle).
			_ = sweepCancel

			// Slice 190: wire the /oauth/revoke (RFC 7009) +
			// /oauth/introspect (RFC 7662) endpoints, the JWT
			// validation middleware on /v1/*, and the revocation-
			// list sweeper goroutine.
			//
			// #2041: both endpoints run an argon2id client-secret verify
			// unauthenticated, so each throttles per client_id and per
			// caller IP (resolved through TRUSTED_PROXY_CIDRS) first.
			revokedStore := revocation.New(pool)
			// #3226: token exchange must not revive an ended token.
			ep.AttachRevocationStore(revokedStore)
			clientAuthRate := positiveIntEnv(logger, "ATLAS_OAUTH_CLIENT_AUTH_RATE_PER_MIN", oauthapi.DefaultClientAuthRatePerMin)
			clientAuthIPRate := positiveIntEnv(logger, "ATLAS_OAUTH_CLIENT_AUTH_IP_RATE_PER_MIN", oauthapi.DefaultClientAuthIPRatePerMin)
			revokeEP := oauthapi.NewRevocationEndpoint(signer, revokedStore, clients, oauthapi.RevocationEndpointConfig{
				Issuer:              issuer,
				ClientRatePerMinute: clientAuthRate,
				IPRatePerMinute:     clientAuthIPRate,
				ClientIP:            authapi.ClientIP,
			})
			introspectEP := oauthapi.NewIntrospectionEndpoint(signer, revokedStore, clients, oauthapi.IntrospectionEndpointConfig{
				Issuer:              issuer,
				SuperAdmins:         superAdmins,
				ClientRatePerMinute: clientAuthRate,
				IPRatePerMinute:     clientAuthIPRate,
				ClientIP:            authapi.ClientIP,
			})
			oauthHandler.AttachRevocationEndpoint(revokeEP)
			oauthHandler.AttachIntrospectionEndpoint(introspectEP)
			logger.Info("atlas: OAuth revocation + introspection endpoints wired",
				"client_auth_rate_per_min", clientAuthRate,
				"client_auth_ip_rate_per_min", clientAuthIPRate)

			// Slice 190: attach the JWT validator to the HTTP server
			// so it prepends jwtmw to the /v1/* chain.
			srv.AttachJWTValidator(signer, revokedStore, issuer, issuer)
			logger.Info("atlas: JWT validation middleware wired", "issuer", issuer)

			// Slice 191: wire the RFC 8628 device-authorization endpoint
			// + the device-code grant + the internal approve/deny
			// handlers. Together these light up the `atlas login`
			// CLI flow.
			deviceCodes := oauthapi.NewDeviceCodeStore(pool)
			deviceAuthEP := oauthapi.NewDeviceAuthorizationEndpoint(clients, deviceCodes, oauthapi.DeviceAuthorizationConfig{
				Issuer:    issuer,
				PublicURL: publicURL,
			})
			deviceApprovalEP := oauthapi.NewDeviceApprovalEndpoint(deviceCodes, oauthapi.DeviceApprovalConfig{
				SuperAdmins: superAdmins,
				Roles:       authz.NewDBRolesResolver(pool),
			})
			ep.AttachDeviceCodeStore(deviceCodes)
			oauthHandler.AttachDeviceAuthorizationEndpoint(deviceAuthEP)
			oauthHandler.AttachDeviceApprovalEndpoint(deviceApprovalEP)
			logger.Info("atlas: OAuth device-authorization endpoints wired",
				"interval_seconds", oauthapi.DevicePollInterval)

			// Slice 191 + 326: the deprecation-event migration URL.
			// Defaults to the docs-site path relative to the issuer
			// when ATLAS_OAUTH_DEPRECATION_URL is unset; an override
			// lets self-host operators point at their own migration
			// runbook. The slice 191 410-Gone responder that consumed
			// this URL was retired in slice 326; the wiring is
			// preserved as "reserved for future deprecation events"
			// so the next API cutover does not have to re-plumb
			// config + env var + flag.
			migrationURL := os.Getenv("ATLAS_OAUTH_DEPRECATION_URL")
			if migrationURL == "" {
				migrationURL = issuer + "/docs/migration/oauth"
			}
			srv.AttachDeprecationMigrationURL(migrationURL)
			logger.Info("atlas: deprecation migration URL configured (reserved; no responder mounted post-slice-326)",
				"migration_url", migrationURL)

			// Slice 190: revocation-list sweeper goroutine. DELETEs
			// rows where expires_at < now() every 5 minutes (decision
			// D4 — matches the auth-code sweeper interval).
			revSweepCtx, revSweepCancel := context.WithCancel(context.Background())
			go runRevokedTokenSweeper(revSweepCtx, revokedStore, logger)
			_ = revSweepCancel
		}
		srv.AttachOAuthHandler(oauthHandler)
		// Surface the active signing key id (not the key bytes — never
		// the bytes) so operators can correlate JWKS responses with the
		// running process at startup.
		if sk, _, err := ks.Get(context.Background()); err == nil {
			logger.Info("atlas: OAuth AS scaffolding wired", "issuer", issuer, "signing_kid", sk.KeyID)
		}

		// Slice 366: scheduled JWT signing-key rotation. The keystore
		// has the active key in scope here; start a background ticker
		// that rotates on a configurable cadence (annual default) and
		// prunes keys past the overlap window after each rotation.
		// ATLAS_KEY_ROTATION_INTERVAL overrides the cadence for dev
		// loops / high-security deployments. Runs with its own
		// context.Background-derived lifetime, matching the existing
		// sweeper goroutines (auth-code, revoked-token). P0-366-1: the
		// scheduler logs only KeyIDs, never key material.
		rotationInterval := keyRotationInterval()
		rotCtx, rotCancel := context.WithCancel(context.Background())
		go runKeyRotationScheduler(rotCtx, ks, rotationInterval, logger)
		_ = rotCancel
		logger.Info("atlas: JWT key rotation scheduler started",
			"interval", rotationInterval.String())
	}

	// Slice 065 bug #1 / AC-3 note: the two bootstrap credential-issuance
	// calls below (IssueBootstrapCredential here, and
	// IssueBootstrapFixedAdminCredential further down) write into the
	// IN-MEMORY credstore.Store — NOT the api_keys table. They do not
	// touch the DB pool at all, so they never hit the
	// pool.Exec-outside-a-transaction RLS-bypass that bug #1 fixed in the
	// authz audit writer; there is no BeginTx/ApplyTenant treatment to
	// apply here. No change is needed on this startup-time issuance path.
	//
	// (OE-435 note: this memory-only property is now specific to THESE
	// bootstrap issuances, which deliberately run before the credstore
	// persistence attach in the pool block below — they are re-minted from
	// the environment on every boot, so persistence would add nothing but
	// api_keys clutter. Credentials issued after startup via the
	// AdminCredentials service DO write through to api_keys and survive
	// restarts.)
	//
	// (Slice 068 correction: an earlier revision of this comment claimed
	// that "phase 6 completing populates api_keys as designed." That is
	// wrong — nothing in the bootstrap flow writes api_keys. The bootstrap
	// uploader authenticates with the in-memory fixed-token credential
	// minted just below, never a DB-backed api_keys row. What slice 065
	// bug #1 actually unblocked is the OPA authz audit writer's write to
	// decision_audit_log: every authenticated request — including phase
	// 6's 50 control-bundle uploads — logs one decision row there, and
	// the bug's RLS-blind write 500'd those requests. The self-host e2e
	// harness's assertion 5 was corrected to check decision_audit_log
	// accordingly.)
	if bootstrapTenant := os.Getenv("ATLAS_BOOTSTRAP_TENANT"); bootstrapTenant != "" {
		cred, bearer, err := srv.IssueBootstrapCredential(bootstrapTenant)
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: bootstrap issue: %v\n", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "atlas: bootstrap credential issued: id=%s tenant=%s bearer=%s\n",
			cred.ID, cred.TenantID, bearer)
	}

	// Slice 037: when ATLAS_BOOTSTRAP_TOKEN is set, mint a fixed-token
	// admin credential for ATLAS_BOOTSTRAP_TENANT. The docker-compose
	// self-host bundle's one-shot atlas-bootstrap container uses this
	// deterministic token to authenticate control-bundle uploads — it
	// cannot consume the random token the block above prints to stderr.
	// This is a self-host bootstrap convenience; .env.example flags the
	// token as a must-rotate value.
	if bootstrapToken := os.Getenv("ATLAS_BOOTSTRAP_TOKEN"); bootstrapToken != "" {
		bootstrapTenant := os.Getenv("ATLAS_BOOTSTRAP_TENANT")
		if bootstrapTenant == "" {
			fmt.Fprintln(os.Stderr, "atlas: ATLAS_BOOTSTRAP_TOKEN set but ATLAS_BOOTSTRAP_TENANT empty — skipping fixed-token credential")
		} else {
			cred, err := srv.IssueBootstrapFixedAdminCredential(bootstrapTenant, bootstrapToken)
			if err != nil {
				fmt.Fprintf(os.Stderr, "atlas: bootstrap fixed-token issue: %v\n", err)
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "atlas: fixed-token admin credential issued: id=%s tenant=%s last4=%s\n",
				cred.ID, cred.TenantID, cred.Last4)

			// Slice 073 — emit the grep-friendly stdout line + write the
			// bootstrap-token file (mode 0600) so a self-host operator
			// has three orthogonal ways to find the token: stderr,
			// `docker compose logs atlas | grep BOOTSTRAP_TOKEN`, and the
			// file at ${ATLAS_DATA_DIR}/bootstrap-token. The file is
			// atomically deleted on first successful sign-in by the
			// /v1/install/mark-first-signin handler (load-bearing P0-A1).
			fmt.Println(platform.SanitizeTokenForLogStdout(bootstrapToken))
			tokenPath := platform.BootstrapTokenPath(os.Getenv("ATLAS_DATA_DIR"))
			if writeErr := platform.WriteBootstrapToken(tokenPath, bootstrapToken); writeErr != nil {
				// Non-fatal: the file is a convenience, not a hard dep.
				// The operator can still find the token in stderr or via
				// `docker compose logs`. Log and continue.
				fmt.Fprintf(os.Stderr, "atlas: bootstrap-token file write skipped: %v\n", writeErr)
			} else {
				fmt.Fprintf(os.Stderr, "atlas: bootstrap-token file written at %s (mode 0600)\n", tokenPath)
			}
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if pool != nil {
		defer pool.Close()
		srv.AttachDB(pool)
		fmt.Fprintf(os.Stderr, "atlas: pgx pool ready\n")

		// Slice 034: wire the DB-backed apikey store. The auth pool
		// (DATABASE_URL = BYPASSRLS migrate role) is used for the
		// lookup-by-hash on the auth hot path; the app pool (RLS-enforced)
		// is used for issue/list/rotate/revoke under a tenant context.
		hasher, hErr := bearer.NewHasher(bearerHashKey)
		if hErr != nil {
			fmt.Fprintf(os.Stderr, "atlas: bearer.NewHasher: %v\n", hErr)
			os.Exit(1)
		}
		var authPool *pgxpool.Pool
		if migURL := os.Getenv("DATABASE_URL"); migURL != "" {
			apCtx, apCancel := context.WithTimeout(ctx, 10*time.Second)
			ap, err := atlasotel.NewTracedPool(apCtx, migURL)
			apCancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "atlas: api-key auth pool: %v\n", err)
			} else {
				authPool = ap
				defer ap.Close()
			}
		}
		apikeySvc := apikeystore.NewStore(pool, authPool, hasher, 0)
		srv.AttachAPIKeyStore(apikeySvc)
		fmt.Fprintf(os.Stderr, "atlas: api_keys store wired (BEARER_HASH_KEY ok)\n")

		// OE-435 (slice 356b chaos gap G-1): persist the in-memory
		// credstore through the api_keys table and rehydrate it now, so
		// push credentials issued to connectors and CI jobs survive a
		// process restart. This attach runs AFTER the bootstrap issuance
		// block above by design — bootstrap credentials are re-minted
		// from the environment on every boot and stay memory-only. Note
		// the authPool caveat: without DATABASE_URL the boot scan runs on
		// the FORCE-RLS app pool and sees zero rows, so previously
		// persisted credentials cannot be rehydrated.
		if authPool == nil {
			fmt.Fprintf(os.Stderr, "atlas: WARNING: DATABASE_URL unset — persisted push credentials cannot be loaded at boot; credentials issued now still persist, but will only be rehydrated on a boot with DATABASE_URL set; password reset links are unavailable (they answer 503): reset a password with `atlas-cli users reset-password` instead\n")
		}
		credsLoaded, cpErr := srv.AttachCredstorePersistence(apikeystore.NewPersister(pool, authPool, hasher))
		if cpErr != nil {
			// Booting without the rehydrated credstore silently reproduces
			// the exact chaos-run failure (every issued credential rejected
			// as Unauthenticated), so fail loud instead of degrading.
			fmt.Fprintf(os.Stderr, "atlas: credstore persistence: %v\n", cpErr)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "atlas: credstore persistence wired (%d credential(s) rehydrated from api_keys)\n", credsLoaded)

		// Slice 508: SCIM provisioning credential store. Same hasher +
		// BYPASSRLS authPool as api_keys (the lookup-by-hash auth path runs
		// before tenant resolution). When wired, the /scim/v2/* endpoints +
		// the admin /v1/admin/scim-credentials routes mount.
		scimCredSvc := scim.NewCredentialStore(pool, authPool, hasher)
		srv.AttachSCIM(scimCredSvc)
		// #3225: local invite links are hashed with the same hasher.
		srv.AttachInvites(invites.NewStore(pool, hasher))
		// #3226: reset links too.
		srv.AttachLocalPasswords(localpassword.NewStore(pool, hasher, superadmin.NewDBChecker(authPool)))
		fmt.Fprintf(os.Stderr, "atlas: scim_credentials store wired (SCIM provisioning ready)\n")

		// Slice 192: wire the BYPASSRLS authPool into the Server so
		// GET /v1/me/tenants can run its bounded `SELECT id, name
		// FROM tenants WHERE id = ANY($1)` query against the
		// caller's verified JWT available_tenants[] claim.
		// authPool MAY be nil (DATABASE_URL unset); the handler
		// falls back to returning tenant IDs without name enrichment.
		srv.AttachAuthPool(authPool)

		// Slice 073: platform_status reader/writer. Read pool is the
		// RLS-bound app pool (public_read RLS policy is USING (true));
		// write pool is the BYPASSRLS migrate pool (atlas_app has no
		// UPDATE policy under FORCE ROW LEVEL SECURITY by design).
		// When authPool is nil (DATABASE_URL not set) the write path is
		// disabled — the public read endpoint still works.
		platformStatus := platform.NewStatus(pool, authPool)
		srv.AttachPlatformStatus(platformStatus)
		srv.AttachPlatformResetter(platformStatus)
		srv.AttachBootstrapTokenPath(platform.BootstrapTokenPath(os.Getenv("ATLAS_DATA_DIR")))
		srv.AttachLogger(logger)
		fmt.Fprintf(os.Stderr, "atlas: platform_status wired (install-state endpoint ready)\n")

		// Slice 037: wire the user-facing auth routes so /auth/local/login
		// mounts. The docker-compose self-host bundle is a local-mode
		// deployment — a default local user signs in with email+password,
		// no external IdP. OIDC is an opt-in post-install step: an admin
		// saves an IdP on the SSO page, and until then the resolver finds
		// no config and /auth/oidc/* answers "unknown IdP" (#2034).
		// secureCookies follows ATLAS_SECURE_COOKIES (default false for
		// the local-HTTP self-host default; operators set it true behind
		// TLS).
		// Slice 198: wire the BYPASSRLS authPool into the users.Store
		// so the OIDC callback handler's bootstrap branch can write
		// across (tenants, users, user_roles, super_admins, me_audit_log)
		// when count(*) FROM tenants == 0. When authPool is nil
		// (DATABASE_URL unset), the bootstrap branch returns
		// ErrBootstrapUnavailable and the handler falls through to the
		// existing UpsertOIDC path (which itself preserves the
		// pre-slice-198 behaviour of erroring on "tenant_id required").
		userStore := users.NewStoreWithAuthPool(pool, authPool)
		sessionStore := sessions.NewStore(pool, 0)
		// #2177: the OIDC state HMAC key. ATLAS_OIDC_STATE_KEY when set,
		// else derived from BEARER_HASH_KEY, so every replica signs and
		// verifies with the same key.
		oidcStateKey, err := oidc.StateKeyFromEnv(bearerHashKey)
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: oidc state key: %v\n", err)
			os.Exit(1)
		}
		// #2534: every request to a tenant's IdP is SSRF-guarded; private
		// issuers only with the deployment opt-in.
		issuerPolicy, err := oidc.IssuerPolicyFromEnv()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
			os.Exit(1)
		}
		// #2034: OIDC sign-in reads the tenant's saved oidc_idp_configs row
		// (PATCH /v1/admin/sso). Only ATLAS_OIDC_LOCAL_MODE=true, for dev,
		// wires the resolver that knows no IdP. A missing secret key does
		// not stop the boot; every saved config then refuses sign-in.
		idpResolver, oidcSource, err := oidcResolverFromEnv(pool, issuerPolicy)
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
			os.Exit(1)
		}
		oidcAuth := oidc.New(idpResolver, oidcStateKey, oidc.WithIssuerPolicy(issuerPolicy))
		secureCookies := os.Getenv("ATLAS_SECURE_COOKIES") == "true"
		// Slice 209: bundle the local-AS deps when OAuth wiring exists.
		// nil when ATLAS_ISSUER_URL is unset OR pool is nil; LocalLogin
		// falls back to the pre-slice-209 behavior in that case.
		var localAS *authapi.LocalASConfig
		if localAuthSigner != nil && localAuthResolver != nil {
			localAS = &authapi.LocalASConfig{
				Signer:   localAuthSigner,
				Resolver: localAuthResolver,
				Issuer:   localAuthIssuer,
			}
		}
		authHandler := authapi.New(oidcAuth, userStore, sessionStore, secureCookies, localAS)
		// Slice 733 AC-1: wire the slice-509 group-to-role resolver so an OIDC
		// login reconciles the user's group-derived roles from the validated
		// groups claim. The resolver is REUSED via oidcGroupDeriver (P0-733-1);
		// it reads/writes under the request's tenant RLS context (pool is the
		// RLS app pool).
		authHandler.AttachGroupDeriver(oidcGroupDeriver{resolver: grouprole.NewResolver(pool)})
		// #1727: a local login may omit tenant_id on a single-tenant
		// install. Resolving the implicit tenant reads `tenants` before
		// any tenant context exists, so it needs the BYPASSRLS authPool.
		if authPool != nil {
			authHandler.AttachImplicitTenantResolver(authapi.PoolImplicitTenantResolver{Q: authPool})
		}
		srv.AttachAuthHandler(authHandler)
		fmt.Fprintf(os.Stderr, "atlas: auth handler wired (/auth/local/login mounted, secure_cookies=%t, local_as_enabled=%t, group_role_derivation=on, oidc_idp_source=%s)\n",
			secureCookies, localAS != nil, oidcSource)

		// Slice 035: construct the OPA engine + decision audit writer
		// once at startup. The engine loads the embedded rego bundle;
		// failure here is fatal because every API path needs the engine
		// to run. The resolver reads user_roles via the app pool (RLS
		// enforced through tenancy context).
		azEngineCtx, azCancel := context.WithTimeout(ctx, 10*time.Second)
		azEngine, err := authz.NewEngine(azEngineCtx, authz.NewDBRolesResolver(pool))
		azCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: authz engine: %v\n", err)
			os.Exit(1)
		}
		// Slice 025: hydrate auditor ABAC attrs (audit_period_ids)
		// from auditor_assignments on every auditor-role request.
		azEngine = azEngine.WithAttrsResolver(auditor.NewDBAttrsResolver(pool))
		azAudit := authz.NewAuditWriter(pool)
		srv.AttachAuthz(azEngine, azAudit)
		fmt.Fprintf(os.Stderr, "atlas: authz OPA engine wired (5 roles + decision audit + auditor attrs)\n")

		// Slice 030: wire the OSCAL export pipeline when the Python
		// oscal-bridge sidecar is configured. OSCAL_BRIDGE_ADDR is the
		// gRPC address of the bridge (e.g. 127.0.0.1:50070). When unset,
		// the export route is simply absent — the bridge is an optional
		// sidecar, not a hard dependency of the platform binary. The
		// signing key comes from OSCAL_SIGNING_KEY (hex-encoded ed25519
		// private key); absent that, a per-process ephemeral key is used
		// (the public key still travels in every bundle manifest, so the
		// signature stays verifiable — see the slice-030 decisions log).
		if bridgeAddr := os.Getenv("OSCAL_BRIDGE_ADDR"); bridgeAddr != "" {
			bridge, bErr := oscal.DialBridge(bridgeAddr)
			if bErr != nil {
				fmt.Fprintf(os.Stderr, "atlas: oscal-bridge dial (%s): %v — OSCAL export disabled\n", bridgeAddr, bErr)
			} else {
				signer, sErr := oscalSignerFromEnv()
				if sErr != nil {
					fmt.Fprintf(os.Stderr, "atlas: oscal signer: %v — OSCAL export disabled\n", sErr)
					_ = bridge.Close()
				} else {
					srv.AttachOscalExporter(oscal.NewExporter(pool, bridge, signer))
					fmt.Fprintf(os.Stderr, "atlas: OSCAL export pipeline wired (bridge=%s)\n", bridgeAddr)
				}
			}
		}

		// Import bundled platform schemas at boot. Idempotent — no-op when
		// every kind is already present in the DB. Requires the connection
		// to have BYPASSRLS (atlas_migrate) because global rows have
		// tenant_id NULL.
		if importerURL := os.Getenv("DATABASE_URL"); importerURL != "" && schemaSvc != nil {
			impCtx, impCancel := context.WithTimeout(ctx, 30*time.Second)
			impPool, err := atlasotel.NewTracedPool(impCtx, importerURL)
			if err != nil {
				fmt.Fprintf(os.Stderr, "atlas: schema import pool: %v\n", err)
			} else {
				impSvc := schemaregistry.NewService(impPool)
				ins, tot, err := impSvc.ImportPlatformSchemas(impCtx, schemaregistry.PlatformSchemasFS())
				if err != nil {
					fmt.Fprintf(os.Stderr, "atlas: schema import: %v\n", err)
				} else {
					fmt.Fprintf(os.Stderr, "atlas: schema import inserted=%d total=%d\n", ins, tot)
				}
				impPool.Close()
			}
			impCancel()
			// Refresh the app-pool-backed cache so HTTP/gRPC see the new
			// rows. This MUST succeed before the HTTP listener starts —
			// `controlsRegistry.IsRegistered` reads this in-memory cache, and
			// an empty cache makes every control-bundle upload 400 with
			// "evidence_kind ... is not registered" (the slice-068 symptom).
			//
			// Retry with backoff because the app role (atlas_app) may not be
			// connectable yet at this point: the docker-compose self-host
			// bundle starts `atlas` in parallel with `atlas-bootstrap`
			// (depends_on: service_started — slice 065), and atlas_app's
			// password is set by bootstrap.sh phase 2.5
			// (`ALTER ROLE atlas_app PASSWORD ...`), which races atlas's
			// boot. A single attempt loses that race on a scram-sha-256
			// cluster (external mode) and fails with SQLSTATE 28P01. The
			// schema rows were already written above via the BYPASSRLS
			// migrate pool, so we only need to wait for the app pool to
			// become authenticable — bootstrap sets the password within a
			// few seconds. ~90s of retries comfortably covers a cold-start
			// migration apply on the target VM without ever hanging the
			// process indefinitely.
			loadErr := retrySchemaCacheLoad(ctx, schemaSvc, 90*time.Second)
			if loadErr != nil {
				fmt.Fprintf(os.Stderr, "atlas: schema cache reload: %v\n", loadErr)
			}
		}
	} else {
		fmt.Fprintln(os.Stderr, "atlas: DATABASE_URL_APP not set — HTTP server will refuse to start")
	}

	// #2781: a fatal subsystem's error cancels ctx, so every loop below
	// drains and the process exits 1 instead of running half-dead.
	run, ctx := newRunGroup(ctx)

	run.fatal("grpc", func() error {
		fmt.Fprintf(os.Stderr, "atlas: gRPC listening on %s\n", grpcAddr)
		return srv.Run(ctx, grpcAddr)
	})

	if pool != nil {
		run.fatal("http", func() error {
			fmt.Fprintf(os.Stderr, "atlas: HTTP listening on %s\n", httpAddr)
			return srv.RunHTTP(ctx, httpAddr)
		})
	}

	// Slice 015: drive the consumer alongside the gRPC + HTTP servers.
	// It shares the same stop signal so SIGTERM tears all three down
	// together.
	if streamConsumer != nil {
		run.fatal("streambuf consumer", func() error {
			fmt.Fprintf(os.Stderr, "atlas: NATS consumer draining %s\n", streambufSubject())
			return streamConsumer.Start(ctx)
		})
	}

	// Slice 012: drive the evaluation ingest subscriber alongside the
	// other consumers. Shares the same stop signal so SIGTERM tears it
	// down with everything else (AC-2).
	if evalSubscriber != nil {
		run.fatal("eval ingest subscriber", func() error {
			fmt.Fprintf(os.Stderr, "atlas: evaluation ingest subscriber starting\n")
			return evalSubscriber.Start(ctx)
		})
	}

	// Slice 016: drive the freshness/drift refresh subscriber alongside the
	// other consumers. Shares the same stop signal so SIGTERM tears it down
	// with everything else (AC-4: refresh on every ledger write).
	if freshnessDriftSubscriber != nil {
		run.fatal("freshness/drift refresh subscriber", func() error {
			fmt.Fprintf(os.Stderr, "atlas: freshness/drift refresh subscriber starting\n")
			return freshnessDriftSubscriber.Start(ctx)
		})
	}

	// Slice 020: drive the risk residual subscriber alongside the other
	// consumers. Shares the same stop signal so SIGTERM tears it down with
	// everything else (AC-5).
	if residualSubscriber != nil {
		run.fatal("risk residual subscriber", func() error {
			fmt.Fprintf(os.Stderr, "atlas: risk residual subscriber starting\n")
			return residualSubscriber.Start(ctx)
		})
	}

	// OE-661: drive the personnel-security worker-event subscriber alongside
	// the other consumers. Shares the same stop signal so SIGTERM tears it
	// down with everything else.
	if personnelSubscriber != nil {
		run.fatal("personnel security worker-event subscriber", func() error {
			fmt.Fprintf(os.Stderr, "atlas: personnel security worker-event subscriber starting\n")
			return personnelSubscriber.Start(ctx)
		})
	}

	// #2175: the reminder and notification jobs follow module switches and
	// module access, through the same moduleaccess answers the API uses.
	// With no app pool there is nothing to read, and the nil Views reaches
	// everyone, as a server with no database does.
	var bgModules *moduleaccess.Views
	if pool != nil {
		bgModules = moduleaccess.NewViews(moduleaccess.NewStore(pool), featureflag.NewStore(pool))
	}

	// Slice 021: exception auto-expiry tick loop. Runs as the migrator
	// role (BYPASSRLS) so the sweep can cross tenants -- the per-tenant
	// transaction inside applies the GUC for RLS-honest writes. Default
	// cadence is 24h; ATLAS_EXCEPTION_EXPIRY_INTERVAL overrides for dev
	// loops. Only mounts when the migrator URL is available (the same
	// guard the schema importer uses); otherwise the platform runs
	// without auto-expiry and the operator must sweep manually.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" {
		expiryCtx, expiryCancel := context.WithTimeout(context.Background(), 10*time.Second)
		expiryPool, err := atlasotel.NewTracedPool(expiryCtx, migratorURL)
		expiryCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: exception expiry pool: %v\n", err)
		} else {
			interval := exception.DefaultExpiryInterval
			if raw := os.Getenv("ATLAS_EXCEPTION_EXPIRY_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_EXCEPTION_EXPIRY_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			expirer := exception.NewExpirer(expiryPool, logger)
			// #2269: re-evaluate each expired exception's control through
			// the app-role pool, so RLS binds the evaluation's writes.
			if pool != nil {
				expirer.WithReevaluate(eval.ExceptionChangeReevaluator(eval.NewEngineFactory(pool), logger))
			}
			run.nonFatal("exception expirer", func() error {
				defer expiryPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: exception expirer ticking every %s\n", interval.String())
				return expirer.Run(ctx, interval)
			})
		}
	}

	// Slice 055: Decision Log overdue-notification tick loop (AC-6). Runs as
	// the migrator role (BYPASSRLS) so the sweep can cross tenants -- the
	// per-tenant transaction inside applies the GUC for RLS-honest writes.
	// Each tick emits one in-app notification per not-yet-notified overdue
	// decision to its decision_maker, paired with one `overdue_notified`
	// row in decisions_audit (the authoritative dedup marker -- P0
	// anti-criterion: never repeated). Default cadence is 24h;
	// ATLAS_DECISION_OVERDUE_INTERVAL overrides for dev loops. Only mounts
	// when the migrator URL is available (the same guard the exception
	// expirer uses).
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" {
		overdueCtx, overdueCancel := context.WithTimeout(context.Background(), 10*time.Second)
		overduePool, err := atlasotel.NewTracedPool(overdueCtx, migratorURL)
		overdueCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: decision overdue pool: %v\n", err)
		} else {
			interval := decision.DefaultOverdueInterval
			if raw := os.Getenv("ATLAS_DECISION_OVERDUE_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_DECISION_OVERDUE_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			notifier := decision.NewNotifier(overduePool, logger).WithModules(bgModules)
			run.nonFatal("decision overdue notifier", func() error {
				defer overduePool.Close()
				fmt.Fprintf(os.Stderr, "atlas: decision overdue notifier ticking every %s\n", interval.String())
				return notifier.Run(ctx, interval)
			})
		}
	}

	// OE-661: personnel-security overdue-offboarding sweep. Runs as the
	// migrator role (BYPASSRLS) to enumerate the tenant ids with overdue open
	// offboarding checklists; each tenant's surfacing runs through the
	// app-role Store under that tenant's GUC (RLS-honest) and notifies the
	// tenant's active users, one notification per (checklist, recipient) ever
	// (the store's dedup probe). Default cadence is 24h, matching the
	// decision-overdue notifier; ATLAS_PERSONNEL_OVERDUE_INTERVAL overrides
	// for dev loops. Only mounts when the migrator URL + the app pool are
	// both available.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		psCtx, psCancel := context.WithTimeout(context.Background(), 10*time.Second)
		psPool, err := atlasotel.NewTracedPool(psCtx, migratorURL)
		psCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: personnel overdue pool: %v\n", err)
		} else {
			interval := personnelsecurity.DefaultOverdueSweepInterval
			if raw := os.Getenv("ATLAS_PERSONNEL_OVERDUE_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_PERSONNEL_OVERDUE_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			psNotifier := personnelsecurity.NewOverdueNotifier(psPool, personnelsecurity.NewStore(pool).WithIngest(ingestSvc), logger).WithModules(bgModules)
			run.nonFatal("personnel overdue notifier", func() error {
				defer psPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: personnel overdue notifier ticking every %s\n", interval.String())
				return psNotifier.Run(ctx, interval)
			})
		}
	}

	// OPENENGINE-658: security-awareness roster sync tick loop. Enumerates
	// tenants with HRIS worker-lifecycle evidence (the ledger is the
	// platform's only view of the HRIS roster -- connectors are push-only,
	// invariant #3) or SCIM-managed users from the migrator pool (BYPASSRLS
	// -- cross-tenant enumeration has no single tenant context), then
	// upserts each tenant's roster into security_training_people under the
	// app pool with tenancy.WithTenant so writes stay RLS-honest. Source
	// deactivations propagate as active=false, which drops people from
	// overdue training reminders. Default cadence is 24h;
	// ATLAS_ROSTER_SYNC_INTERVAL overrides for dev loops.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		rsCtx, rsCancel := context.WithTimeout(context.Background(), 10*time.Second)
		rsPool, err := atlasotel.NewTracedPool(rsCtx, migratorURL)
		rsCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: roster sync pool: %v\n", err)
		} else {
			interval := securityawareness.DefaultRosterSyncInterval
			if raw := os.Getenv("ATLAS_ROSTER_SYNC_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_ROSTER_SYNC_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			rs := securityawareness.NewRosterSyncer(rsPool, pool, logger)
			run.nonFatal("security awareness roster sync", func() error {
				defer rsPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: security awareness roster sync ticking every %s\n", interval.String())
				return rs.Run(ctx, interval)
			})
		}
	}

	// Slice 012: time-based control-state recompute (AC-2, second half).
	// Freshness decays with wall-clock -- a control `fresh` yesterday is
	// `stale` today even with no new evidence -- so the engine must
	// re-evaluate on a schedule independent of ingest. Runs as the migrator
	// role (BYPASSRLS) to enumerate tenants; each tenant's evaluation runs
	// through an app-role Engine for RLS-honest writes. Only mounts when
	// the migrator URL + the app pool are both available. Cadence defaults
	// to hourly; ATLAS_EVAL_RECOMPUTE_INTERVAL overrides for dev loops.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		schedCtx, schedCancel := context.WithTimeout(context.Background(), 10*time.Second)
		schedPool, err := atlasotel.NewTracedPool(schedCtx, migratorURL)
		schedCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: eval scheduler pool: %v\n", err)
		} else {
			interval := eval.DefaultRecomputeInterval
			if raw := os.Getenv("ATLAS_EVAL_RECOMPUTE_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_EVAL_RECOMPUTE_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			scheduler := eval.NewScheduler(schedPool, eval.NewEngineFactory(pool), logger)
			run.fatal("eval scheduler", func() error {
				defer schedPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: eval scheduler ticking every %s\n", interval.String())
				return scheduler.Run(ctx, interval)
			})
		}
	}

	// Slice 016: daily 00:00 UTC freshness + drift read-model recompute
	// (AC-4, first half). Freshness decays with wall-clock and drift is a
	// day-over-day delta -- both need a guaranteed daily recompute even when
	// no new evidence arrives. Runs as the migrator role (BYPASSRLS) to
	// enumerate tenants; each tenant's refresh runs through app-role Stores
	// for RLS-honest writes. The scheduler wakes hourly and fires the sweep
	// the first time it observes a new UTC calendar day. Only mounts when
	// the migrator URL + the app pool are both available.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		fdCtx, fdCancel := context.WithTimeout(context.Background(), 10*time.Second)
		fdPool, err := atlasotel.NewTracedPool(fdCtx, migratorURL)
		fdCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: freshness/drift scheduler pool: %v\n", err)
		} else {
			tickCheck := freshnessdrift.DefaultDailyTickCheck
			if raw := os.Getenv("ATLAS_FRESHNESS_DRIFT_TICK_CHECK"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					tickCheck = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_FRESHNESS_DRIFT_TICK_CHECK=%q invalid: %v\n", raw, perr)
				}
			}
			fdScheduler := freshnessdrift.NewScheduler(fdPool, freshnessdrift.NewRefresherFactory(pool), logger)
			run.fatal("freshness/drift scheduler", func() error {
				defer fdPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: freshness/drift scheduler checking every %s\n", tickCheck.String())
				return fdScheduler.Run(ctx, tickCheck)
			})
		}
	}

	// Slice 076: metrics catalog seeder (boot-time, runs once) + 15-min
	// evaluator scheduler. The seeder embeds catalogs/metrics/*.yaml; the
	// scheduler enumerates tenants from the migrator pool and runs each
	// computed-metric evaluator under the app pool with tenancy.WithTenant.
	// ATLAS_METRICS_INTERVAL overrides the 15-min cadence for dev loops.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		mctx, mcancel := context.WithTimeout(context.Background(), 10*time.Second)
		mPool, err := atlasotel.NewTracedPool(mctx, migratorURL)
		mcancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: metrics scheduler pool: %v\n", err)
		} else {
			registry := metricseval.NewRegistry(pool)
			seeder := metricscatalog.NewSeeder(mPool)
			seedCtx, seedCancel := context.WithTimeout(context.Background(), 30*time.Second)
			report, serr := seeder.SeedFromEmbedded(seedCtx, registry)
			seedCancel()
			if serr != nil {
				fmt.Fprintf(os.Stderr, "atlas: metrics seeder: %v\n", serr)
			} else {
				fmt.Fprintf(os.Stderr, "atlas: metrics catalog seeded (%d metrics, %d edges)\n",
					report.MetricsApplied, report.EdgesApplied)
			}
			interval := metricsscheduler.DefaultInterval
			if raw := os.Getenv("ATLAS_METRICS_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_METRICS_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			ms := metricsscheduler.New(mPool, pool, registry, logger)
			run.fatal("metrics scheduler", func() error {
				defer mPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: metrics scheduler ticking every %s\n", interval.String())
				return ms.Run(ctx, interval)
			})
		}
	}

	// Slice 439: evidence-staleness rollup scheduler. The PRODUCER of
	// `evidence.staleness` notifications. An in-process tick-loop (mirroring
	// the metrics scheduler — no external cron, single-VM self-host target)
	// that, on a HONEST named cadence (every 6h — NOT "continuous
	// monitoring", canvas anti-pattern), enumerates tenants from the migrator
	// (BYPASSRLS) pool and runs each tenant's staleness rollup under the app
	// pool with tenancy.WithTenant. Per-control alerts fire every tick; the
	// weekly digest fires only on the Monday-09:00-UTC tick. Both writes are
	// idempotent, so the tenant boundary (RLS) + the dedup ledger keep
	// re-runs safe. ATLAS_STALENESS_INTERVAL overrides the 6h cadence for dev
	// loops. The already-merged delivery channels (slice 445/543/582) consume
	// the rows this producer writes.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		sPool, err := atlasotel.NewTracedPool(sctx, migratorURL)
		scancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: staleness scheduler pool: %v\n", err)
		} else {
			interval := stalenesssched.DefaultRecomputeInterval
			if raw := os.Getenv("ATLAS_STALENESS_INTERVAL"); raw != "" {
				if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
					interval = d
				} else {
					fmt.Fprintf(os.Stderr, "atlas: ATLAS_STALENESS_INTERVAL=%q invalid: %v\n", raw, perr)
				}
			}
			ss := stalenesssched.New(sPool, pool, logger)
			run.fatal("staleness scheduler", func() error {
				defer sPool.Close()
				fmt.Fprintf(os.Stderr, "atlas: staleness scheduler ticking every %s (weekly digest Mondays 09:00 UTC)\n", interval.String())
				return ss.Run(ctx, interval)
			})
		}
	}

	// #2038: control import suggestion sweeper. A background suggestion run
	// dies with its process, leaving the batch pending; this fails batches
	// pending past a cutoff, once at start and every 10 minutes. The
	// migrator pool only lists tenant IDs; each tenant's update runs on the
	// app pool under tenancy.WithTenant. Safe on every replica (FOR UPDATE
	// SKIP LOCKED).
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		ciPool, err := atlasotel.NewTracedPool(cctx, migratorURL)
		ccancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: control import sweeper pool: %v\n", err)
		} else {
			sweeper := controlimport.NewSweeper(ciPool, pool, logger, controlimport.DefaultStaleSuggestionsAfter)
			run.nonFatal("control import sweeper", func() error {
				defer ciPool.Close()
				return sweeper.Run(ctx, controlimport.DefaultSweepInterval)
			})
		}
	}

	// #2714: exception Idempotency-Key sweeper. Deletes keys past the 24h
	// window, once at start and hourly. The migrator pool only lists tenant
	// IDs; each tenant's delete runs on the app pool under tenancy.WithTenant.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		ictx, icancel := context.WithTimeout(context.Background(), 10*time.Second)
		idemPool, err := atlasotel.NewTracedPool(ictx, migratorURL)
		icancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: exception idempotency sweeper pool: %v\n", err)
		} else {
			idemSweeper := exception.NewIdempotencySweeper(idemPool, pool, logger)
			run.nonFatal("exception idempotency sweeper", func() error {
				defer idemPool.Close()
				return idemSweeper.Run(ctx, exception.DefaultIdempotencySweepInterval)
			})
		}
	}

	// Slice 582: notification-channel digest scheduler. An in-process
	// tick-loop (mirroring the metrics + backup schedulers — no external
	// cron, single-VM self-host target, D1) that, once per UTC day,
	// enumerates the opted-in (tenant, user) pairs per channel (email /
	// Slack / webhook) and drives the EXISTING slice-445/543 DeliverDigest
	// sinks under each user's own tenant context. Enumeration uses the
	// migrator (BYPASSRLS) pool — the deliberate cross-tenant read of
	// (tenant, user) keys only; per-user delivery re-reads RLS-scoped
	// through the app pool. Only channels with config present are mounted;
	// inert channels (no SMTP host / no webhook URL) are skipped so the
	// driver never spins on a channel that can never deliver.
	// ATLAS_DIGEST_INTERVAL overrides the daily cadence for dev loops.
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && pool != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
		dPool, err := atlasotel.NewTracedPool(dctx, migratorURL)
		dcancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: digest scheduler pool: %v\n", err)
		} else {
			var channels []notifyscheduler.Channel

			// Email channel (slice 445) — mounts only when SMTP is configured.
			emailCfg := notifyemail.ConfigFromEnv()
			if emailCfg.Enabled() {
				emailCh := notifyemail.NewChannel(pool, notifyemail.NewSMTPProvider(emailCfg), emailCfg.BaseURL).WithModules(bgModules)
				channels = append(channels, notifyscheduler.EmailChannel(emailCh))
			}

			// Slack channel (slice 543) — mounts only when a webhook URL is set.
			slackCfg := notifyslack.ConfigFromEnv()
			if slackCfg.Enabled() {
				slackCh := notifyslack.NewChannel(pool, notifyslack.NewHTTPTransport(slackCfg, notifyslack.SSRFPolicy()), slackCfg.BaseURL).WithModules(bgModules)
				channels = append(channels, notifyscheduler.SlackChannel(slackCh))
			}

			// Webhook channel (slice 543) — mounts only when a URL is set and
			// passes the SSRF guard (a rejected target fails fast, log-only).
			webhookCfg := notifywebhook.ConfigFromEnv()
			if webhookCfg.Enabled() {
				transport, terr := notifywebhook.NewHTTPTransport(webhookCfg, notifywebhook.SSRFPolicy())
				if terr != nil {
					fmt.Fprintf(os.Stderr, "atlas: webhook digest channel: %v\n", terr)
				} else {
					webhookCh := notifywebhook.NewChannel(pool, transport, webhookCfg.BaseURL).WithModules(bgModules)
					channels = append(channels, notifyscheduler.WebhookChannel(webhookCh))
				}
			}

			if len(channels) == 0 {
				fmt.Fprintln(os.Stderr, "atlas: digest scheduler — no channels configured, not started")
				dPool.Close()
			} else {
				interval := notifyscheduler.DefaultInterval
				if raw := os.Getenv("ATLAS_DIGEST_INTERVAL"); raw != "" {
					if d, perr := time.ParseDuration(raw); perr == nil && d > 0 {
						interval = d
					} else {
						fmt.Fprintf(os.Stderr, "atlas: ATLAS_DIGEST_INTERVAL=%q invalid: %v\n", raw, perr)
					}
				}
				ds := notifyscheduler.New(dPool, channels, logger)
				run.nonFatal("digest scheduler", func() error {
					defer dPool.Close()
					fmt.Fprintf(os.Stderr, "atlas: digest scheduler ticking every %s (%d channels)\n",
						interval.String(), len(channels))
					return ds.Run(ctx, interval)
				})
			}
		}
	}

	// Slice 510: automated backup + scheduled restore-verification. Two
	// in-process tick-loops (mirroring the exception-expiry / metrics
	// schedulers — no external cron for the single-VM self-host target).
	// Both run as the migrator role (BYPASSRLS): a backup is a full
	// cross-tenant dump (the deliberate, deployment-privileged RLS-boundary
	// crossing the slice doc names) and backup_runs is granted to
	// atlas_migrate ONLY (P0-510-1). Only mounts when the migrator URL is
	// available (the same guard the other sweeps use) and
	// ATLAS_BACKUP_ENABLED does not turn them off.
	bcfg := backup.ConfigFromEnv()
	if bcfg.InvalidEnabled != "" {
		fmt.Fprintf(os.Stderr, "atlas: ATLAS_BACKUP_ENABLED=%q is not a boolean; backups stay on\n", bcfg.InvalidEnabled)
	}
	if !bcfg.Enabled {
		fmt.Fprintln(os.Stderr, "atlas: in-process backup and restore-verification are off (ATLAS_BACKUP_ENABLED=false)")
	}
	if migratorURL := os.Getenv("DATABASE_URL"); migratorURL != "" && bcfg.Enabled {
		bkCtx, bkCancel := context.WithTimeout(context.Background(), 10*time.Second)
		bkPool, err := atlasotel.NewTracedPool(bkCtx, migratorURL)
		bkCancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "atlas: backup pool: %v\n", err)
		} else {
			target, terr := backup.BuildTarget(context.Background(), bcfg, os.Getenv("ATLAS_BACKUP_S3_ENDPOINT"))
			if terr != nil {
				fmt.Fprintf(os.Stderr, "atlas: backup target: %v\n", terr)
				bkPool.Close()
			} else {
				backuper := backup.NewBackuper(bkPool, target, bcfg, logger)
				verifier := backup.NewVerifier(bkPool, target, migratorURL, bcfg.MaintenanceDB, logger)
				// D9 / AC-6: on a failure, raise an in-app notification that
				// composes with the slice-445 email channel. Targets the
				// configured alert tenant + recipient (defaults to the
				// bootstrap tenant); inert (log-only) when unconfigured.
				alertTenant, alertRecipient := backup.AlertConfigFromEnv(os.LookupEnv)
				alerter := backup.NewNotificationAlerter(bkPool, alertTenant, alertRecipient, logger)
				backuper.SetAlertHook(alerter)
				verifier.SetAlertHook(alerter)
				// Both loops share bkPool; close it only once both have
				// returned (they both stop on ctx cancel). An inner WaitGroup
				// coordinates the single close without a double-close race.
				var bkWG sync.WaitGroup
				bkWG.Add(2)
				run.add(func() {
					bkWG.Wait()
					bkPool.Close()
				})
				go func() {
					defer bkWG.Done()
					fmt.Fprintf(os.Stderr, "atlas: backup scheduler ticking every %s (target=%s)\n",
						bcfg.Interval.String(), bcfg.TargetKind)
					backuper.RunBackup(ctx, bcfg.Interval)
				}()
				go func() {
					defer bkWG.Done()
					fmt.Fprintf(os.Stderr, "atlas: restore-verification scheduler ticking every %s\n",
						bcfg.VerifyInterval.String())
					verifier.RunVerify(ctx, bcfg.VerifyInterval)
				}()
			}
		}
	}

	collected := run.wait()
	if streamConn != nil {
		streamConn.Close()
	}
	if len(collected) > 0 {
		for _, err := range collected {
			fmt.Fprintf(os.Stderr, "atlas: %v\n", err)
		}
		os.Exit(1)
	}
}

// streambufSubject surfaces the default subject for the boot log line.
func streambufSubject() string { return streambuf.DefaultSubject }

// retrySchemaCacheLoad calls schemaSvc.LoadFromDB on the app pool, retrying
// with a fixed 2s backoff until it succeeds or `budget` elapses. The common
// transient failure is `password authentication failed for user
// "atlas_app"` (SQLSTATE 28P01) during the docker-compose self-host bundle's
// parallel atlas / atlas-bootstrap startup window, before bootstrap.sh has
// run `ALTER ROLE atlas_app PASSWORD ...`. Each LoadFromDB call gets its own
// 10s timeout. Returns nil on the first success, or the last error if the
// budget runs out (the caller logs it; boot continues, matching the prior
// non-fatal behaviour). Respects ctx cancellation so SIGTERM during boot is
// honoured.
func retrySchemaCacheLoad(ctx context.Context, schemaSvc *schemaregistry.Service, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	attempt := 0
	for {
		attempt++
		loadCtx, loadCancel := context.WithTimeout(ctx, 10*time.Second)
		err := schemaSvc.LoadFromDB(loadCtx)
		loadCancel()
		if err == nil {
			if attempt > 1 {
				fmt.Fprintf(os.Stderr, "atlas: schema cache loaded after %d attempt(s)\n", attempt)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gave up after %d attempt(s): %w", attempt, err)
		}
		fmt.Fprintf(os.Stderr, "atlas: schema cache reload attempt %d failed (retrying): %v\n", attempt, err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("cancelled after %d attempt(s): %w", attempt, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// positiveIntEnv reads a positive integer from key, falling back when
// it is unset, malformed or not positive. A set-but-unusable value is
// logged so the operator learns their setting was ignored.
func positiveIntEnv(logger *slog.Logger, key string, fallback int) int {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	if v, err := strconv.Atoi(raw); err == nil && v > 0 {
		return v
	}
	logger.Warn("atlas: ignoring invalid env value; using default",
		"key", key, "value", raw, "default", fallback)
	return fallback
}

// oscalSignerFromEnv builds the slice-030 export-bundle signer. When
// OSCAL_SIGNING_KEY is set (hex-encoded 32-byte ed25519 seed or 64-byte
// private key) it is loaded; otherwise a fresh per-process ephemeral keypair is
// generated. The ephemeral path is acceptable because the public key
// travels in every bundle manifest — the signature stays verifiable;
// it just is not anchored to a long-lived identity (the cosign-keyless
// upgrade is the v3 revisit item in the slice-030 decisions log).
func oscalSignerFromEnv() (*oscal.Signer, error) {
	raw := os.Getenv("OSCAL_SIGNING_KEY")
	if raw == "" {
		return oscal.NewEphemeralSigner()
	}
	return oscal.NewSignerFromHex(raw)
}

// oidcGroupDeriver adapts the slice-509 grouprole.Resolver to the
// authapi.OIDCGroupDeriver surface the OIDC callback calls on login (slice 733
// AC-1). It is a thin mapping shim: it translates the callback's validated
// (idpConfigID, userID, groups) into a grouprole.DeriveInput with Source=OIDC.
// It carries NO mapping/derivation logic — that lives entirely in the resolver
// (P0-733-1). The resolver fails closed on an unmapped group, holds the
// last-admin guard, never auto-creates a role, and never touches
// origin='manual' roles (P0-733-3 / AC-4). Only validated claims reach here
// because the callback invokes it strictly after ID-token verification
// (P0-733-2).
type oidcGroupDeriver struct {
	resolver *grouprole.Resolver
}

// DeriveOnLogin reconciles the user's group-derived roles via the slice-509
// resolver. ctx carries the tenant RLS context the OIDC handler established, so
// the resolver reads the tenant's mappings + reconciles under RLS (P0-733-4).
func (d oidcGroupDeriver) DeriveOnLogin(ctx context.Context, idpConfigID uuid.UUID, userID string, groups []string) error {
	_, err := d.resolver.Derive(ctx, grouprole.DeriveInput{
		UserID:      userID,
		IDPConfigID: idpConfigID,
		Groups:      groups,
		Source:      grouprole.SourceOIDC,
	})
	return err
}

// runAuthCodeSweeper is the slice-189 sweeper goroutine. Every 5
// minutes it DELETEs auth-code rows whose created_at is older than
// 1 hour. The 1-hour grace beyond the 60-second TTL prevents races
// with in-flight redemptions. Logged at INFO with the count deleted.
//
// The goroutine runs until ctx is cancelled (process shutdown).
func runAuthCodeSweeper(ctx context.Context, store *oauthcode.Store, logger *slog.Logger) {
	const (
		interval = 5 * time.Minute
		grace    = 1 * time.Hour
	)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Run one sweep immediately on startup so the first cleanup
	// doesn't wait the full interval.
	doSweep(ctx, store, grace, logger)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			doSweep(ctx, store, grace, logger)
		}
	}
}

func doSweep(ctx context.Context, store *oauthcode.Store, grace time.Duration, logger *slog.Logger) {
	cutoff := time.Now().UTC().Add(-grace)
	sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := store.SweepExpired(sweepCtx, cutoff)
	if err != nil {
		logger.Warn("atlas: oauth_auth_codes sweep failed", "err", err)
		return
	}
	if n > 0 {
		logger.Info("atlas: oauth_auth_codes swept", "rows_deleted", n)
	}
}

// runRevokedTokenSweeper is the slice-190 revocation-list sweeper.
// Every 5 minutes it DELETEs oauth_revoked_tokens rows whose
// expires_at < now() — those tokens have already failed the JWT
// validator's exp check, so the revocation row is dead weight. The
// goroutine runs until ctx is cancelled (process shutdown). Decision
// D4 in docs/audit-log/190-jwt-middleware-r2-decisions.md.
func runRevokedTokenSweeper(ctx context.Context, store *revocation.Store, logger *slog.Logger) {
	const interval = 5 * time.Minute
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Run once immediately so the first cleanup doesn't wait the
	// full interval.
	doRevokedSweep(ctx, store, logger)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			doRevokedSweep(ctx, store, logger)
		}
	}
}

func doRevokedSweep(ctx context.Context, store *revocation.Store, logger *slog.Logger) {
	sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := store.Sweep(sweepCtx)
	if err != nil {
		logger.Warn("atlas: oauth_revoked_tokens sweep failed", "err", err)
		return
	}
	if n > 0 {
		logger.Info("atlas: oauth_revoked_tokens swept", "rows_deleted", n)
	}
}

// defaultKeyRotationInterval is the slice-366 default cadence for the
// scheduled JWT signing-key rotation: annual. ADR-0003 § Key rotation
// strategy originally penciled 90 days; the slice-366 spec lands on
// annual as the v1 default (operators on high-security deployments
// shorten via ATLAS_KEY_ROTATION_INTERVAL). The discrepancy is recorded
// in docs/audit-log/366-jwt-key-rotation-decisions.md (D2).
const defaultKeyRotationInterval = 365 * 24 * time.Hour

// keyRotationInterval resolves the rotation cadence from
// ATLAS_KEY_ROTATION_INTERVAL (a Go duration string), falling back to
// the annual default. A non-parseable or non-positive value logs to
// stderr and uses the default.
func keyRotationInterval() time.Duration {
	raw := os.Getenv("ATLAS_KEY_ROTATION_INTERVAL")
	if raw == "" {
		return defaultKeyRotationInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		fmt.Fprintf(os.Stderr, "atlas: ATLAS_KEY_ROTATION_INTERVAL=%q invalid: %v — using default %s\n",
			raw, err, defaultKeyRotationInterval)
		return defaultKeyRotationInterval
	}
	return d
}

// keyRotator is the keystore surface the rotation scheduler needs.
// Satisfied by *fsstore.Store; narrowed to an interface so the
// scheduler is unit-testable with a fake. P0-366-1: none of these
// methods expose key material.
type keyRotator interface {
	Rotate(ctx context.Context) error
	Prune(ctx context.Context, cutoff time.Time) ([]string, error)
	Get(ctx context.Context) (keystore.SigningKey, []keystore.VerificationKey, error)
}

// runKeyRotationScheduler is the slice-366 scheduled rotation goroutine.
// Every `interval` it rotates the signing key, then prunes keys past the
// overlap window. It does NOT rotate immediately on startup — the active
// key from the previous boot is still within its cryptoperiod (rotating
// on every restart would churn the JWKS needlessly). The goroutine runs
// until ctx is cancelled (process shutdown).
//
// AC-7: every rotation writes one structured audit log line carrying the
// previous + new signing KeyIDs, the actor ("scheduler"), and the event
// name. Key rotation is a PLATFORM-level event (the keystore + JWKS are
// shared across tenants), so it is logged via the structured logger
// rather than a per-tenant audit-log table — see the slice-366 decisions
// log D3. P0-366-1: only KeyIDs appear; never key bytes.
func runKeyRotationScheduler(ctx context.Context, ks keyRotator, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			doKeyRotation(ctx, ks, logger)
		}
	}
}

// doKeyRotation performs one rotation + prune cycle and emits the AC-7
// audit log line. Errors are logged and the cycle is abandoned until the
// next tick (a failed rotation leaves the prior key active — fail-safe).
func doKeyRotation(ctx context.Context, ks keyRotator, logger *slog.Logger) {
	before, _, err := ks.Get(ctx)
	if err != nil {
		logger.Error("atlas: key-rotation: read active key", "err", err)
		return
	}
	if err := ks.Rotate(ctx); err != nil {
		logger.Error("atlas: key-rotation: rotate failed", "previous_signing_kid", before.KeyID, "err", err)
		return
	}
	after, _, err := ks.Get(ctx)
	if err != nil {
		logger.Error("atlas: key-rotation: read new key", "err", err)
		return
	}
	// AC-7: forensic audit line for the rotation event. Platform-level
	// event; no tenant. KeyIDs only (P0-366-1).
	logger.Info("atlas: audit_event=key_rotation",
		"actor", "scheduler",
		"event", "key_rotation",
		"previous_signing_kid", before.KeyID,
		"new_signing_kid", after.KeyID,
		"occurred_at", time.Now().UTC().Format(time.RFC3339))

	// Prune keys past the overlap window. The active signer is never
	// pruned (P0-366-2). Prune failure is non-fatal — the rotation
	// itself already succeeded; stale keys are pruned on the next tick.
	cutoff := fsstore.PruneCutoff(time.Now(), fsstore.DefaultAccessTokenLifetime, fsstore.DefaultRotationOverlap)
	removed, err := ks.Prune(ctx, cutoff)
	if err != nil {
		logger.Warn("atlas: key-rotation: prune failed", "err", err)
		return
	}
	if len(removed) > 0 {
		logger.Info("atlas: key-rotation: pruned keys past overlap window",
			"count", len(removed), "pruned_kids", removed)
	}
}

// buildArtifactStore wires the slice-036 artifact store from ARTIFACTS_*
// (security-atlas#1928). Unset ARTIFACTS_BUCKET keeps the store off: the
// /v1/artifacts routes stay unmounted and attachment uploads answer 503,
// as before. A configured store that cannot reach its bucket exits the
// process, the same fail-fast posture as an unreachable NATS_URL: an
// operator who set the variables expects uploads to work, and finding out
// at first upload is worse than a boot that names the cause. Credentials
// come from the AWS SDK default chain and are never logged.
func buildArtifactStore(pool *pgxpool.Pool) *artifact.Store {
	cfg, ok, err := artifact.ConfigFromEnv(os.LookupEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: artifact store: %v\n", err)
		os.Exit(1)
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "atlas: artifact store off (%s unset); file uploads unavailable\n", artifact.EnvBucket)
		return nil
	}
	if pool == nil {
		fmt.Fprintf(os.Stderr, "atlas: artifact store off (no database); file uploads unavailable\n")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := artifact.Build(ctx, pool, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "atlas: artifact store: %v\n", err)
		os.Exit(1)
	}
	endpoint := cfg.Endpoint
	if u, perr := url.Parse(endpoint); perr == nil {
		endpoint = u.Redacted() // never print userinfo, if an operator put any there
	}
	fmt.Fprintf(os.Stderr, "atlas: artifact store ready (bucket=%s endpoint=%s path_style=%t)\n",
		cfg.Bucket, endpoint, cfg.UsePathStyle)
	return store
}
