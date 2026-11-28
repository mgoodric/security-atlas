// Package sdk is the security-atlas Go push SDK. Wraps the generated
// EvidenceIngestService gRPC client with a small, stable surface area.
package sdk

import (
	"context"
	"crypto/tls"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	evidencev1 "github.com/mgoodric/security-atlas/gen/proto/evidence/v1"
)

// MetadataAuthorization is the gRPC metadata key carrying the bearer token.
// BearerPrefix is the required prefix on its value.
const (
	MetadataAuthorization = "authorization"
	BearerPrefix          = "Bearer "
)

// Client is a thread-safe Evidence push client. Use NewClient to construct.
type Client struct {
	conn     *grpc.ClientConn
	stub     evidencev1.EvidenceIngestServiceClient
	bearer   string
	ownsConn bool
	retry    RetryConfig
}

// Option configures the Client.
type Option func(*options)

type options struct {
	insecure bool
	tls      *tls.Config
	retry    RetryConfig
}

// RetryConfig controls Push retry/backoff behavior.
//
// Retries are only attempted for transport-class gRPC statuses:
// Unavailable and DeadlineExceeded. The same EvidenceRecord pointer is
// re-sent unchanged on every attempt, so the idempotency_key and canonical
// record hash remain stable and server-side dedup absorbs a successful
// re-send.
type RetryConfig struct {
	// MaxAttempts is the total attempts including the first RPC. Values less
	// than 1 are treated as 1, which disables retry.
	MaxAttempts int
	// BaseDelay is the first retry delay before jitter is applied.
	BaseDelay time.Duration
	// MaxDelay caps every backoff sleep, after jitter. Zero means no cap.
	MaxDelay time.Duration
	// Jitter is the fractional +/- spread applied to each delay.
	// Values below 0 are treated as 0; values above 1 are treated as 1.
	Jitter float64
}

// DefaultRetryConfig is the documented SDK retry schedule: one initial Push
// plus retries after 1s, 2s, 4s, and 8s, with 20% jitter (MaxDelay caps the
// jittered 8s at 8s).
var DefaultRetryConfig = RetryConfig{
	MaxAttempts: 5,
	BaseDelay:   time.Second,
	MaxDelay:    8 * time.Second,
	Jitter:      0.20,
}

// WithInsecure disables TLS. Only valid when endpoint is a loopback
// address; refuses non-loopback endpoints to prevent accidental plaintext
// over the wire.
func WithInsecure() Option {
	return func(o *options) { o.insecure = true }
}

// WithTLSConfig overrides the default TLS configuration (system roots).
func WithTLSConfig(c *tls.Config) Option {
	return func(o *options) { o.tls = c }
}

// WithRetryConfig overrides DefaultRetryConfig for Push. Set MaxAttempts to
// 1 to disable retry. Out-of-range fields are clamped (see RetryConfig).
func WithRetryConfig(c RetryConfig) Option {
	return func(o *options) { o.retry = normalizeRetryConfig(c) }
}

// NewClient dials endpoint and prepares a Client. bearer is the bearer
// token issued by AdminCredentials.Issue; it is sent on every RPC.
func NewClient(endpoint, bearer string, opts ...Option) (*Client, error) {
	if bearer == "" {
		return nil, fmt.Errorf("sdk: bearer token is required")
	}

	conn, err := Dial(endpoint, opts...)
	if err != nil {
		return nil, err
	}
	return &Client{
		conn:     conn,
		stub:     evidencev1.NewEvidenceIngestServiceClient(conn),
		bearer:   bearer,
		ownsConn: true,
		retry:    retryFromOptions(opts),
	}, nil
}

// Dial opens a gRPC connection to endpoint with the transport the options
// select: TLS (system roots, TLS 1.2+) by default, or plaintext under
// WithInsecure, which refuses any endpoint IsLoopbackEndpoint rejects.
// NewClient dials through it, and so does every connector's
// ConnectorRegistry dial, so --insecure is loopback-only on every gRPC path
// and not only on the push path (#2257). The caller owns the returned conn.
func Dial(endpoint string, opts ...Option) (*grpc.ClientConn, error) {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}

	var transport grpc.DialOption
	switch {
	case o.insecure:
		if !IsLoopbackEndpoint(endpoint) {
			return nil, fmt.Errorf("sdk: WithInsecure refuses non-loopback endpoint %q", endpoint)
		}
		transport = grpc.WithTransportCredentials(insecure.NewCredentials())
	default:
		cfg := o.tls
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		transport = grpc.WithTransportCredentials(credentials.NewTLS(cfg))
	}

	conn, err := grpc.NewClient(endpoint, transport)
	if err != nil {
		return nil, fmt.Errorf("sdk: dial %s: %w", endpoint, err)
	}
	return conn, nil
}

// Close releases the underlying gRPC connection if the Client owns it.
// Clients constructed via NewClientFromConn return nil — the caller closes
// the conn they passed in.
func (c *Client) Close() error {
	if !c.ownsConn {
		return nil
	}
	return c.conn.Close()
}

// Push sends one evidence record, retrying Unavailable and DeadlineExceeded
// per the client's RetryConfig; every other status is terminal. ctx bounds
// the whole operation, backoff sleeps included. Errors wrap the last gRPC
// error so callers can use status.Code or errors.As to extract its status;
// when ctx ends during a backoff sleep the error wraps both ctx.Err() and
// that last gRPC error.
func (c *Client) Push(ctx context.Context, record *evidencev1.EvidenceRecord) (*evidencev1.EvidenceReceipt, error) {
	ctx = metadata.AppendToOutgoingContext(ctx, MetadataAuthorization, BearerPrefix+c.bearer)
	req := &evidencev1.PushRequest{Record: record}
	for attempt := 1; ; attempt++ {
		resp, err := c.stub.Push(ctx, req)
		if err == nil {
			return resp.GetReceipt(), nil
		}
		if attempt >= c.retry.MaxAttempts || !isRetryable(err) {
			return nil, fmt.Errorf("sdk: push: %w", err)
		}
		timer := time.NewTimer(c.retry.delay(attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("sdk: push: %w (last attempt: %w)", ctx.Err(), err)
		case <-timer.C:
		}
	}
}

// NewClientFromConn builds a Client around an existing grpc.ClientConn
// (typical in tests using bufconn). The Client does not own the conn; its
// Close() is a no-op so the caller can close their own. Only WithRetryConfig
// is meaningful here; transport options are ignored because conn is already
// dialed.
func NewClientFromConn(conn *grpc.ClientConn, bearer string, opts ...Option) *Client {
	return &Client{
		conn:     conn,
		stub:     evidencev1.NewEvidenceIngestServiceClient(conn),
		bearer:   bearer,
		ownsConn: false,
		retry:    retryFromOptions(opts),
	}
}

// retryFromOptions normalizes the result so a caller who has reassigned
// the exported DefaultRetryConfig still gets the same clamps as
// WithRetryConfig.
func retryFromOptions(opts []Option) RetryConfig {
	o := options{retry: DefaultRetryConfig}
	for _, opt := range opts {
		opt(&o)
	}
	return normalizeRetryConfig(o.retry)
}

// isRetryable reports whether a Push failure is transport-class. Application
// statuses are terminal, including AlreadyExists (idempotency mismatch),
// Unauthenticated (a retry cannot revive a wiped credential, slice 356b D1),
// ResourceExhausted (oversized record) and Aborted (the server already
// retried a concurrent audit-period freeze, #3060).
func isRetryable(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	default:
		return false
	}
}

// maxBackoff bounds every delay before jitter. At MaxInt64/4 (about 73
// years) a full +/-100% jitter keeps 2*spread+1 and d+jitter inside int64,
// so rand.Int64N cannot panic and the sum cannot wrap negative.
const maxBackoff = time.Duration(math.MaxInt64 / 4)

func normalizeRetryConfig(c RetryConfig) RetryConfig {
	c.MaxAttempts = max(c.MaxAttempts, 1)
	c.BaseDelay = min(max(c.BaseDelay, 0), maxBackoff)
	c.MaxDelay = min(max(c.MaxDelay, 0), maxBackoff)
	if c.MaxDelay > 0 && c.BaseDelay > c.MaxDelay {
		c.BaseDelay = c.MaxDelay
	}
	if math.IsNaN(c.Jitter) {
		c.Jitter = 0
	}
	c.Jitter = min(max(c.Jitter, 0), 1)
	return c
}

// delay is the sleep before retry number retryNumber (1-based): BaseDelay
// doubled once per earlier retry and saturated at maxBackoff, jittered, then
// capped at MaxDelay.
func (c RetryConfig) delay(retryNumber int) time.Duration {
	d := min(c.BaseDelay, maxBackoff)
	for i := 1; i < retryNumber; i++ {
		if (c.MaxDelay > 0 && d >= c.MaxDelay) || d >= maxBackoff {
			break
		}
		d = min(2*d, maxBackoff)
	}
	if spread := int64(float64(d) * c.Jitter); spread > 0 {
		d += time.Duration(rand.Int64N(2*spread+1) - spread) //nolint:gosec // backoff jitter, not a secret
	}
	if c.MaxDelay > 0 && d > c.MaxDelay {
		return c.MaxDelay
	}
	return d
}
