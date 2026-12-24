package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

// Not parallel: it swaps the default logger.
func TestRecoverInterceptor(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	bg := context.Background()
	incoming := func(v string) context.Context {
		return metadata.NewIncomingContext(bg, metadata.Pairs("x-request-id", v))
	}
	for name, tc := range map[string]struct {
		ctx    context.Context
		wantID any
	}{
		"no request ID":        {bg, nil},
		"ID on the context":    {requestidmw.WithRequestID(bg, id), id},
		"ID in the metadata":   {incoming(id), id},
		"malformed ID dropped": {incoming("not-an-id"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			_, err := recoverInterceptor()(tc.ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/example.Service/Call"},
				func(context.Context, any) (any, error) { panic("example panic value") })

			if s := status.Convert(err); s.Code() != codes.Internal || s.Message() != "internal error" {
				t.Errorf("status = %v %q, want Internal \"internal error\"", s.Code(), s.Message())
			}
			if n := strings.Count(buf.String(), "\n"); n != 1 {
				t.Fatalf("log lines = %d, want 1:\n%s", n, buf.String())
			}
			var line map[string]any
			if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			if line["panic"] != "example panic value" || line["method"] != "/example.Service/Call" {
				t.Errorf("log = %v, want the panic value and method", line)
			}
			if stack, _ := line["stack"].(string); !strings.Contains(stack, "grpc_recover_test.go") {
				t.Errorf("stack does not reach the panic site: %q", stack)
			}
			if line["request_id"] != tc.wantID {
				t.Errorf("request_id = %v, want %v", line["request_id"], tc.wantID)
			}
		})
	}
}
