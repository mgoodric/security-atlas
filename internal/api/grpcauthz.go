package api

// Role decisions for gRPC. Every RPC is decided by the same OPA engine as
// HTTP, on the input HTTP builds, before its handler runs. There is no gRPC
// rule: a method names the HTTP request whose decision applies to it. A
// method with no entry is refused.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// grpcTimeout bounds the role lookup, and separately the audit write, so a
// caller with no deadline cannot wait on a stuck pool.
const grpcTimeout = 2 * time.Second

// httpTwin is the HTTP request whose decision an RPC takes.
type httpTwin struct{ method, path string }

// The two connector registry RPCs have no HTTP route. Register takes the
// decision for an evidence push, since a connector registers with the key it
// pushes with. List takes the decision for a read of a "connectors" resource,
// which only the program-wide read roles hold.
var grpcTwins = map[string]httpTwin{
	evidencev1.EvidenceIngestService_Push_FullMethodName:          {http.MethodPost, "/v1/evidence:push"},
	connectorsv1.ConnectorRegistryService_Register_FullMethodName: {http.MethodPost, "/v1/evidence:push"},
	connectorsv1.ConnectorRegistryService_List_FullMethodName:     {http.MethodGet, "/v1/connectors"},
	adminv1.AdminCredentialsService_Issue_FullMethodName:          {http.MethodPost, "/v1/admin/credentials"},
	adminv1.AdminCredentialsService_List_FullMethodName:           {http.MethodGet, "/v1/admin/credentials"},
	adminv1.AdminCredentialsService_Rotate_FullMethodName:         {http.MethodPost, "/v1/admin/credentials/{id}/rotate"},
	adminv1.AdminCredentialsService_Revoke_FullMethodName:         {http.MethodPost, "/v1/admin/credentials/{id}/revoke"},
	adminv1.AdminCredentialsService_ResetBootstrap_FullMethodName: {http.MethodPost, "/v1/admin/install/reset-bootstrap"},
}

// logRefusal is the trace every refused RPC leaves.
func logRefusal(ctx context.Context, method string, cred credstore.Credential) {
	slog.WarnContext(ctx, "grpc call refused",
		"method", method, "key_id", cred.ID, "tenant_id", cred.TenantID)
}

// attachedRoles is the live user_roles lookup of the fallback engine. The
// pool is read per call: it is attached after New returns.
type attachedRoles struct{ s *Server }

func (a attachedRoles) RolesFor(ctx context.Context, tenantID, userID string) ([]authz.Role, error) {
	return authz.NewDBRolesResolver(a.s.dbPool).RolesFor(ctx, tenantID, userID)
}

// grpcEngine is the attached engine. A server with none attached (no
// database) still serves gRPC, so it decides with the embedded bundle rather
// than let calls through.
func (s *Server) grpcEngine() (*authz.Engine, error) {
	if s.authzEngine != nil {
		return s.authzEngine, nil
	}
	return s.fallbackEngine()
}

// authorizeInterceptor runs after authInterceptor, which puts the credential
// on the context. server is called per request: it is built after the gRPC
// server is.
func authorizeInterceptor(server func() *Server) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		cred, err := server().authorizeRPC(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		resp, err := handler(authctx.WithCredential(ctx, cred), req)
		// A handler can refuse what the policy allowed, such as an admin
		// RPC called by a key that holds the role but not the admin flag.
		if status.Code(err) == codes.PermissionDenied {
			logRefusal(ctx, info.FullMethod, cred)
		}
		return resp, err
	}
}

// refuseStreams answers every streaming call with a refusal: the two
// interceptors above are unary, so a streaming method would run with no
// authentication and no role decision. A first streaming method replaces
// this with stream forms of both.
func refuseStreams() grpc.StreamServerInterceptor {
	return func(_ any, stream grpc.ServerStream, info *grpc.StreamServerInfo, _ grpc.StreamHandler) error {
		slog.WarnContext(stream.Context(), "grpc call refused", "method", info.FullMethod)
		return status.Error(codes.PermissionDenied, "forbidden")
	}
}

// authorizeRPC decides fullMethod for the caller on ctx and audits the
// decision as authzmw does: a refusal stands whether or not its row is
// written, and an allow that cannot be audited fails, as Unavailable so that
// a client retries it: the handler has not run. It returns the
// credential with the live roles the decision used (#2428).
func (s *Server) authorizeRPC(ctx context.Context, fullMethod string) (credstore.Credential, error) {
	cred, ok := authctx.CredentialFromContext(ctx)
	if !ok {
		return cred, status.Error(codes.Unauthenticated, "no credential in context")
	}
	twin, ok := grpcTwins[fullMethod]
	if !ok {
		logRefusal(ctx, fullMethod, cred)
		return cred, status.Error(codes.PermissionDenied, "forbidden")
	}

	// What tenancymw does for HTTP. A credential with no tenant keeps ctx:
	// it has no user_roles to look up.
	tctx := ctx
	if withTenant, err := tenancy.WithTenant(ctx, cred.TenantID); err == nil {
		tctx = withTenant
	}

	engine, err := s.grpcEngine()
	if err != nil {
		slog.ErrorContext(ctx, "grpc authz: no engine", "method", fullMethod, "error", err)
		return cred, status.Error(codes.Internal, "authorize: internal error")
	}
	dctx, cancel := context.WithTimeout(tctx, grpcTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(dctx, twin.method, "http://grpc"+twin.path, nil)
	if err != nil {
		slog.ErrorContext(ctx, "grpc authz: build request", "method", fullMethod, "error", err)
		return cred, status.Error(codes.Internal, "authorize: internal error")
	}
	in := authz.BuildInput(r, nil)
	decision, err := engine.Decide(dctx, in)
	if err != nil {
		logRefusal(ctx, fullMethod, cred)
		slog.ErrorContext(ctx, "grpc authz: decide", "method", fullMethod, "key_id", cred.ID, "error", err)
		if errors.Is(err, authz.ErrDependencyUnavailable) || dctx.Err() != nil {
			return cred, status.Error(codes.Unavailable, "authorize: role lookup failed")
		}
		return cred, status.Error(codes.Internal, "authorize: internal error")
	}

	rec := authz.AuditRecord{
		TenantID:     in.TenantID,
		UserID:       in.User.ID,
		UserRoles:    in.User.Roles,
		Action:       in.Action,
		ResourceType: in.Resource.Type,
		ResourceID:   in.Resource.ID,
		Result:       "allow",
		Reason:       decision.Reason,
		PolicyHits:   decision.PolicyHits,
		// The request as it arrived: a gRPC call is a POST to the method name.
		RequestPath:   fullMethod,
		RequestMethod: http.MethodPost,
	}
	if !decision.Allow {
		rec.Result = "deny"
		logRefusal(ctx, fullMethod, cred)
	}
	if s.authzAudit != nil {
		actx, acancel := context.WithTimeout(context.WithoutCancel(tctx), grpcTimeout)
		defer acancel()
		if _, err := s.authzAudit.Write(actx, rec); err != nil {
			slog.ErrorContext(ctx, "grpc authz: audit write failed", "method", fullMethod, "key_id", cred.ID, "error", err)
			if decision.Allow {
				return cred, status.Error(codes.Unavailable, "audit log write failed")
			}
		}
	}
	if !decision.Allow {
		return cred, status.Error(codes.PermissionDenied, "forbidden")
	}

	cred.TenantRoles = nil
	for _, role := range decision.LiveRoles {
		cred.TenantRoles = append(cred.TenantRoles, string(role))
	}
	return cred, nil
}
