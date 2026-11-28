package sdk_test

// Push retry behavior against an in-process bufconn server: transport-class
// statuses are retried with the byte-identical record, application statuses
// are terminal, and a context that ends mid-backoff still surfaces the last
// gRPC status. Carried over from #1620 (recovered OE-436) with the branches
// its review found untested (#3099).

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
	sdk "github.com/mgoodric/security-atlas/pkg/sdk-go"
)

// noSleep retries immediately so tests never wait on a real backoff.
func noSleep(attempts int) sdk.Option {
	return sdk.WithRetryConfig(sdk.RetryConfig{MaxAttempts: attempts})
}

func TestPushRetriesTransportFailureWithSameRecordBytes(t *testing.T) {
	t.Parallel()

	const idem = "retry-dedup-key"
	want := &evidencev1.EvidenceReceipt{RecordId: "record-retry-dedup", Hash: "hash-retry-dedup"}
	var firstHash string
	srv := &fakePushServer{handle: func(_ context.Context, req *evidencev1.PushRequest, attempt int) (*evidencev1.PushResponse, error) {
		hash, err := deterministicRecordHash(req.GetRecord())
		if err != nil {
			return nil, status.Errorf(codes.Internal, "hash: %v", err)
		}
		if attempt == 1 {
			// The ledger committed but the response was lost.
			firstHash = hash
			return nil, status.Error(codes.Unavailable, "response lost after ledger commit")
		}
		if req.GetRecord().GetIdempotencyKey() != idem || hash != firstHash {
			return nil, status.Error(codes.AlreadyExists, "same key with different bytes")
		}
		return &evidencev1.PushResponse{Receipt: want}, nil
	}}
	client := sdk.NewClientFromConn(startSDKBufconn(t, srv), "test-bearer", noSleep(2))

	receipt, err := client.Push(context.Background(), testEvidenceRecord(idem))
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if receipt.GetRecordId() != want.GetRecordId() {
		t.Fatalf("record_id = %q; want %q", receipt.GetRecordId(), want.GetRecordId())
	}
	if n := srv.attempts(); n != 2 {
		t.Fatalf("attempts = %d; want 2", n)
	}
}

func TestPushRetriesDeadlineExceededUntilMaxAttempts(t *testing.T) {
	t.Parallel()

	srv := &fakePushServer{handle: func(context.Context, *evidencev1.PushRequest, int) (*evidencev1.PushResponse, error) {
		return nil, status.Error(codes.DeadlineExceeded, "temporary deadline")
	}}
	client := sdk.NewClientFromConn(startSDKBufconn(t, srv), "test-bearer", noSleep(3))

	_, err := client.Push(context.Background(), testEvidenceRecord("deadline-retry"))
	if got := status.Code(err); got != codes.DeadlineExceeded {
		t.Fatalf("status.Code(err) = %v; want DeadlineExceeded; err=%v", got, err)
	}
	if n := srv.attempts(); n != 3 {
		t.Fatalf("attempts = %d; want 3", n)
	}
}

func TestPushTerminalStatusesAreNotRetried(t *testing.T) {
	t.Parallel()

	for _, code := range []codes.Code{
		codes.AlreadyExists,     // idempotency mismatch
		codes.Unauthenticated,   // slice 356b D1: a wiped credential
		codes.ResourceExhausted, // oversized record
		codes.Aborted,           // #3060: server already retried a freeze
		codes.InvalidArgument,
		codes.PermissionDenied,
		codes.FailedPrecondition,
		codes.Internal,
	} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			srv := &fakePushServer{handle: func(context.Context, *evidencev1.PushRequest, int) (*evidencev1.PushResponse, error) {
				return nil, status.Error(code, "terminal")
			}}
			client := sdk.NewClientFromConn(startSDKBufconn(t, srv), "test-bearer", noSleep(5))

			_, err := client.Push(context.Background(), testEvidenceRecord("terminal"))
			if got := status.Code(err); got != code {
				t.Fatalf("status.Code(err) = %v; want %v; err=%v", got, code, err)
			}
			if n := srv.attempts(); n != 1 {
				t.Fatalf("attempts = %d; want 1", n)
			}
		})
	}
}

func TestPushMaxAttemptsBelowOneAttemptsOnce(t *testing.T) {
	t.Parallel()

	srv := &fakePushServer{handle: func(context.Context, *evidencev1.PushRequest, int) (*evidencev1.PushResponse, error) {
		return nil, status.Error(codes.Unavailable, "down")
	}}
	client := sdk.NewClientFromConn(startSDKBufconn(t, srv), "test-bearer", noSleep(0))

	if _, err := client.Push(context.Background(), testEvidenceRecord("once")); status.Code(err) != codes.Unavailable {
		t.Fatalf("status.Code(err) = %v; want Unavailable", status.Code(err))
	}
	if n := srv.attempts(); n != 1 {
		t.Fatalf("attempts = %d; want 1", n)
	}
}

func TestPushContextCancelledMidBackoffKeepsLastStatus(t *testing.T) {
	t.Parallel()

	srv := &fakePushServer{handle: func(context.Context, *evidencev1.PushRequest, int) (*evidencev1.PushResponse, error) {
		return nil, status.Error(codes.Unavailable, "down")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel once the first attempt has returned to the client, so the
	// cancellation lands in the backoff sleep and not in the RPC.
	cancelAfterRPC := grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		err := invoker(ctx, method, req, reply, cc, opts...)
		cancel()
		return err
	})
	client := sdk.NewClientFromConn(startSDKBufconn(t, srv, cancelAfterRPC), "test-bearer",
		sdk.WithRetryConfig(sdk.RetryConfig{MaxAttempts: 5, BaseDelay: time.Hour, MaxDelay: time.Hour}))

	start := time.Now()
	_, err := client.Push(ctx, testEvidenceRecord("cancel-mid-backoff"))
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("Push took %v; the hour-long backoff was not interrupted", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is(err, context.Canceled) = false; err=%v", err)
	}
	if got := status.Code(err); got != codes.Unavailable {
		t.Fatalf("status.Code(err) = %v; want the last attempt's Unavailable; err=%v", got, err)
	}
	var st interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &st) || st.GRPCStatus().Message() != "down" {
		t.Fatalf("errors.As did not recover the last gRPC status; err=%v", err)
	}
	if n := srv.attempts(); n != 1 {
		t.Fatalf("attempts = %d; want 1", n)
	}
}

func TestPushSendsBearerOnEveryAttempt(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var seen []string
	srv := &fakePushServer{handle: func(ctx context.Context, _ *evidencev1.PushRequest, attempt int) (*evidencev1.PushResponse, error) {
		mu.Lock()
		seen = append(seen, authorizationHeader(ctx))
		mu.Unlock()
		if attempt < 3 {
			return nil, status.Error(codes.Unavailable, "down")
		}
		return &evidencev1.PushResponse{Receipt: &evidencev1.EvidenceReceipt{RecordId: "ok"}}, nil
	}}
	client := sdk.NewClientFromConn(startSDKBufconn(t, srv), "tok", noSleep(3))

	if _, err := client.Push(context.Background(), testEvidenceRecord("bearer")); err != nil {
		t.Fatalf("Push: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("attempts = %d; want 3", len(seen))
	}
	for i, v := range seen {
		if v != sdk.BearerPrefix+"tok" {
			t.Fatalf("attempt %d authorization = %q; want exactly one %q", i+1, v, sdk.BearerPrefix+"tok")
		}
	}
}

type fakePushServer struct {
	evidencev1.UnimplementedEvidenceIngestServiceServer

	mu     sync.Mutex
	n      int
	handle func(context.Context, *evidencev1.PushRequest, int) (*evidencev1.PushResponse, error)
}

func (s *fakePushServer) Push(ctx context.Context, req *evidencev1.PushRequest) (*evidencev1.PushResponse, error) {
	s.mu.Lock()
	s.n++
	attempt := s.n
	s.mu.Unlock()
	return s.handle(ctx, req, attempt)
}

func (s *fakePushServer) attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// authorizationHeader returns the incoming authorization values, joined, so a
// duplicated bearer shows up as a mismatch.
func authorizationHeader(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	return strings.Join(md.Get(sdk.MetadataAuthorization), ",")
}

func startSDKBufconn(t *testing.T, srv evidencev1.EvidenceIngestServiceServer, extra ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()

	lis := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer()
	evidencev1.RegisterEvidenceIngestServiceServer(grpcServer, srv)
	go func() { _ = grpcServer.Serve(lis) }()
	t.Cleanup(grpcServer.Stop)

	opts := append([]grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}, extra...)
	conn, err := grpc.NewClient("passthrough://bufconn", opts...)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func testEvidenceRecord(idem string) *evidencev1.EvidenceRecord {
	payload, err := structpb.NewStruct(map[string]any{"status": "ok"})
	if err != nil {
		panic(err)
	}
	return &evidencev1.EvidenceRecord{
		IdempotencyKey: idem,
		EvidenceKind:   "test.kind.v1",
		SchemaVersion:  "1.0.0",
		ControlId:      "scf:TST-01",
		Scope:          []*evidencev1.ScopeDimension{{Key: "environment", Values: []string{"test"}}},
		ObservedAt:     timestamppb.New(time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)),
		Result:         evidencev1.Result_RESULT_PASS,
		Payload:        payload,
		SourceAttribution: &evidencev1.SourceAttribution{
			ActorType: "connector",
			ActorId:   "connector:test",
		},
	}
}

func deterministicRecordHash(record *evidencev1.EvidenceRecord) (string, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(record)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
