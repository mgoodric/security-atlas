package api

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/authzmw"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/authz"
)

func TestGRPCEveryMethodHasADecision(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for service, info := range New(Config{}).GRPC.GetServiceInfo() {
		for _, m := range info.Methods {
			full := "/" + service + "/" + m.Name
			seen[full] = true
			if _, ok := grpcTwins[full]; !ok {
				t.Errorf("%s has no role decision", full)
			}
			if m.IsClientStream || m.IsServerStream {
				t.Errorf("%s streams; the unary interceptor does not cover it", full)
			}
		}
	}
	for full := range grpcTwins {
		if !seen[full] {
			t.Errorf("%s is not a served method", full)
		}
	}
}

func unboundCred(labels ...string) credstore.Credential {
	id := "key_" + uuid.NewString()
	return credstore.Credential{ID: id, UserID: id, TenantID: uuid.NewString(), OwnerRoles: labels}
}

// Every RPC answers as the HTTP middleware answers its twin, for every role,
// and the push and registry RPCs admit the roles the docs name.
func TestGRPCRolesMatchHTTP(t *testing.T) {
	t.Parallel()
	s := New(Config{})
	engine, err := s.grpcEngine()
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	pushers := "unlabelled admin grc_engineer control_owner"
	documented := map[string]string{
		evidencev1.EvidenceIngestService_Push_FullMethodName:          pushers,
		connectorsv1.ConnectorRegistryService_Register_FullMethodName: pushers,
		connectorsv1.ConnectorRegistryService_List_FullMethodName:     "unlabelled admin grc_engineer",
	}
	for method, twin := range grpcTwins {
		for _, label := range []string{"unlabelled", "admin", "grc_engineer", "control_owner", "auditor", "viewer", "platform-eng"} {
			cred := unboundCred(label)
			if label == "unlabelled" {
				cred = unboundCred()
			}
			ctx := authctx.WithCredential(context.Background(), cred)

			served := false
			h := authzmw.Middleware(engine, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
			req := httptest.NewRequest(twin.method, twin.path, nil).WithContext(ctx)
			h.ServeHTTP(httptest.NewRecorder(), req)

			_, err := s.authorizeRPC(ctx, method)
			if (err == nil) != served {
				t.Errorf("%s %s: gRPC = %v, HTTP allowed = %t", method, label, err, served)
			}
			if err != nil && status.Code(err) != codes.PermissionDenied {
				t.Errorf("%s %s: code = %v", method, label, err)
			}
			if want, ok := documented[method]; ok {
				allowed := strings.Contains(" "+want+" ", " "+label+" ")
				if (err == nil) != allowed {
					t.Errorf("%s %s: allowed = %t, want %t", method, label, err == nil, allowed)
				}
			}
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// Not parallel: it swaps the default logger.
func TestGRPCHandlerRefusalLeavesATrace(t *testing.T) {
	s := New(Config{})
	buf := captureLog(t)

	// The policy allows an admin-labelled key; the handler wants the flag.
	cred := unboundCred("admin")
	method := adminv1.AdminCredentialsService_List_FullMethodName
	_, err := authorizeInterceptor(func() *Server { return s })(
		authctx.WithCredential(context.Background(), cred), nil, &grpc.UnaryServerInfo{FullMethod: method},
		func(ctx context.Context, _ any) (any, error) { return s.adminSvc.List(ctx, &adminv1.ListRequest{}) })
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("List = %v; want PermissionDenied", err)
	}
	for _, want := range []string{cred.ID, cred.TenantID, method} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("trace lacks %q: %s", want, buf.String())
		}
	}
}

// Not parallel: it swaps the default logger.
func TestGRPCRefusalLeavesATrace(t *testing.T) {
	s := New(Config{})
	buf := captureLog(t)

	cred := unboundCred("viewer")
	ctx := authctx.WithCredential(context.Background(), cred)
	for _, method := range []string{evidencev1.EvidenceIngestService_Push_FullMethodName, "/example.v1.Unlisted/Call"} {
		buf.Reset()
		_, err := s.authorizeRPC(ctx, method)
		if status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != "forbidden" {
			t.Fatalf("%s = %v", method, err)
		}
		for _, want := range []string{cred.ID, cred.TenantID, method} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("%s: trace lacks %q: %s", method, want, buf.String())
			}
		}
	}
}

// A writer with no pool fails every write. An allowed call then does not run
// and is retryable; a refusal is answered as usual.
func TestGRPCAuditWriteFailure(t *testing.T) {
	t.Parallel()
	s := New(Config{})
	s.authzAudit = authz.NewAuditWriter(nil)
	method := evidencev1.EvidenceIngestService_Push_FullMethodName

	for label, want := range map[string]codes.Code{
		"grc_engineer": codes.Unavailable,
		"viewer":       codes.PermissionDenied,
	} {
		ran := false
		_, err := authorizeInterceptor(func() *Server { return s })(
			authctx.WithCredential(context.Background(), unboundCred(label)), nil,
			&grpc.UnaryServerInfo{FullMethod: method},
			func(context.Context, any) (any, error) { ran = true; return nil, nil })
		if status.Code(err) != want || ran {
			t.Errorf("%s: err = %v, handler ran = %t; want %v, false", label, err, ran, want)
		}
	}
}

// The server answers no streaming method, whatever is registered on it.
func TestGRPCStreamNotServed(t *testing.T) {
	t.Parallel()
	s := New(Config{})
	ran := false
	s.GRPC.RegisterService(&grpc.ServiceDesc{
		ServiceName: "example.v1.Streams",
		Streams: []grpc.StreamDesc{{
			StreamName:    "Watch",
			ServerStreams: true,
			Handler:       func(any, grpc.ServerStream) error { ran = true; return nil },
		}},
	}, nil)

	lis := bufconn.Listen(1 << 16)
	go func() { _ = s.GRPC.Serve(lis) }()
	t.Cleanup(s.GRPC.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	stream, err := conn.NewStream(context.Background(), &grpc.StreamDesc{ServerStreams: true}, "/example.v1.Streams/Watch")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// RecvMsg reports the server's status; a served stream would end in EOF.
	err = stream.RecvMsg(&adminv1.ListResponse{})
	s.GRPC.Stop()
	if status.Code(err) != codes.PermissionDenied || ran {
		t.Errorf("stream = %v, handler ran = %t; want PermissionDenied, false", err, ran)
	}
}
