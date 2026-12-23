// Package pdfrender provides a process-wide governor for the headless-Chrome
// (chromedp) PDF render path shared by every PDF export (board,
// questionnaire, walkthrough and policy).
//
// Slice 475 — the PDF endpoints render via headless chromium. Under sustained
// load the render previously neither completed (200) within its deadline nor
// degraded cleanly to 503: a deadline-exceeded chromedp error fell through the
// handler's ErrChromeUnavailable check and surfaced as a 500 (or, worse, a
// request that hung past the client deadline). This package makes the render
// path degrade DETERMINISTICALLY:
//
//   - a single, shared concurrency cap (semaphore) so a burst of PDF requests
//     across BOTH packages cannot exhaust headless Chrome — the whole point of
//     a SHARED limiter is that chrome is one OS-level resource; a per-package
//     cap would let board+questionnaires bursting together exceed it (decisions
//     log D1);
//   - a bounded wait for a slot — over-cap callers wait up to a budget then are
//     rejected with ErrQueueSaturated (mapped to 503), never blocked forever;
//   - a share of the slots and of the queue per person and per tenant, so one
//     requester exporting many PDFs cannot keep everyone else out (share.go);
//   - a bounded, env-tunable render deadline — a deadline-exceeded render is
//     reported as ErrRenderDeadline (mapped to 503), never a 500 / hang.
//
// The taxonomy (ErrQueueSaturated / ErrRenderDeadline / the renderer's own
// ErrChromeUnavailable) lets the handler emit a WARN that distinguishes "chrome
// absent" from "render deadline exceeded" from "render queue saturated"
// (AC-5).
//
// This is complementary to slices 340/341, which fixed chromedp CONNECTION
// SETUP (the WSURLReadTimeout watchdog). chromedp v0.23's exec allocator talks
// to Chrome over a pipe, so that websocket watchdog no longer exists. This
// package governs RENDER-TIME behavior either way.
package pdfrender

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"
)

// Tunables. All three are overridable by env var so an operator on a
// resource-constrained or unusually loaded host can adjust without a rebuild
// (AC-2 / AC-3). Defaults are chosen for a single-VM self-host (CLAUDE.md
// deployment target):
//
//   - DefaultRenderTimeout (90s) is raised well above the ~30s that flaked on
//     a loaded CI runner so a healthy render completes with generous headroom
//     while still bounding a hang (decisions log D2). Override:
//     ATLAS_PDF_RENDER_TIMEOUT (Go duration, e.g. "120s").
//   - DefaultMaxConcurrency (2) caps simultaneous chrome renders so a burst
//     cannot spawn unbounded headless-chrome processes (decisions log D3).
//     Override: ATLAS_PDF_RENDER_MAX_CONCURRENCY (positive integer).
//   - DefaultQueueWait (15s) is how long an over-cap caller waits for a slot
//     before degrading to 503 (decisions log D4). Override:
//     ATLAS_PDF_RENDER_QUEUE_WAIT (Go duration, e.g. "20s"). A zero/negative
//     override means "do not wait" (fail fast when the cap is full).
const (
	DefaultRenderTimeout  = 90 * time.Second
	DefaultMaxConcurrency = 2
	DefaultQueueWait      = 15 * time.Second

	envRenderTimeout  = "ATLAS_PDF_RENDER_TIMEOUT"
	envMaxConcurrency = "ATLAS_PDF_RENDER_MAX_CONCURRENCY"
	envQueueWait      = "ATLAS_PDF_RENDER_QUEUE_WAIT"
	envRequirePDF     = "ATLAS_REQUIRE_PDF"
)

// RetryAfterSeconds is the Retry-After hint a handler sends with the 503 for
// a transient degradation (ErrRenderDeadline, ErrQueueSaturated). It matches
// DefaultQueueWait: by then a slot held by a render ahead in the queue has
// usually freed. A missing chrome is not transient and gets no hint (#2786).
const RetryAfterSeconds = int(DefaultQueueWait / time.Second)

// RequireRealPDF reports whether ATLAS_REQUIRE_PDF is set to a true value.
// The CI integration job sets it because its runner has Chrome: there, a
// PDF handler test under the default limiter must get a 200 `%PDF-` body,
// and a 503 is a failure rather than graceful degradation. Without it (a
// developer machine with no Chrome) the tests accept 503 and log it.
func RequireRealPDF() bool {
	ok, _ := strconv.ParseBool(os.Getenv(envRequirePDF))
	return ok
}

var (
	// ErrRenderDeadline signals the bounded render deadline elapsed before the
	// render produced a PDF. The HTTP handler maps this to 503 (graceful
	// degradation) — NEVER a 500 or a hung request (AC-1).
	ErrRenderDeadline = errors.New("pdfrender: render deadline exceeded")

	// ErrQueueSaturated signals the concurrency cap is full and the bounded
	// wait for a slot elapsed. The HTTP handler maps this to 503 (AC-3).
	ErrQueueSaturated = errors.New("pdfrender: render queue saturated")

	// errShareExhausted refuses a requester, or their tenant, that already has
	// its share of the queue. It wraps ErrQueueSaturated, so every handler
	// answers it as it answers a full queue.
	errShareExhausted = fmt.Errorf("%w: requester or tenant is at its share", ErrQueueSaturated)
)

// Limiter is the process-wide render governor. The zero value is not usable;
// use the package-level Default or construct one with New.
type Limiter struct {
	renderTimeout time.Duration
	queueWait     time.Duration
	slots         int
	shares        Shares

	mu      sync.Mutex
	running int
	waiting []*waiter // in arrival order
	tenants map[string]*usage
	persons map[string]*usage
	grants  uint64 // counts grants, to order who was served last

	gaveUp func() // tests only: runs when a queued render stops waiting
}

// New builds a Limiter from explicit values, with the default Shares.
// maxConcurrency < 1 is clamped to 1 (a non-positive cap would deadlock every
// render). Exposed for tests; the production path uses Default.
func New(maxConcurrency int, renderTimeout, queueWait time.Duration) *Limiter {
	return NewWithShares(maxConcurrency, renderTimeout, queueWait, DefaultShares(maxConcurrency))
}

// NewWithShares is New with explicit per-person and per-tenant shares. A slot
// share is clamped to between 1 and maxConcurrency, a queue share to 0 or more.
func NewWithShares(maxConcurrency int, renderTimeout, queueWait time.Duration, shares Shares) *Limiter {
	maxConcurrency = max(maxConcurrency, 1)
	if renderTimeout <= 0 {
		renderTimeout = DefaultRenderTimeout
	}
	return &Limiter{
		renderTimeout: renderTimeout,
		queueWait:     queueWait,
		slots:         maxConcurrency,
		shares:        shares.clamp(maxConcurrency),
		tenants:       map[string]*usage{},
		persons:       map[string]*usage{},
	}
}

var (
	defaultOnce sync.Once
	defaultLim  *Limiter
)

var defaultMu sync.RWMutex

// Default returns the process-wide shared Limiter, constructed once from the
// environment. Every PDF export shares this single instance so
// the concurrency cap governs TOTAL chrome usage, not per-package usage
// (decisions log D1).
func Default() *Limiter {
	defaultMu.RLock()
	if defaultLim != nil {
		l := defaultLim
		defaultMu.RUnlock()
		return l
	}
	defaultMu.RUnlock()

	defaultOnce.Do(func() {
		defaultMu.Lock()
		if defaultLim == nil {
			slots := envMaxConcurrencyValue()
			defaultLim = NewWithShares(
				slots,
				envRenderTimeoutValue(),
				envQueueWaitValue(),
				envSharesValue(slots),
			)
		}
		defaultMu.Unlock()
	})
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultLim
}

// SetDefaultForTest swaps the process-wide limiter and returns a restore func.
// It exists so integration tests can deterministically drive the degradation
// paths (e.g. a tiny render deadline → ErrRenderDeadline → 503, or a 1-slot
// cap → ErrQueueSaturated → 503) without a real slow/contended chrome. NOT for
// production use.
func SetDefaultForTest(l *Limiter) (restore func()) {
	defaultMu.Lock()
	prev := defaultLim
	defaultLim = l
	defaultMu.Unlock()
	return func() {
		defaultMu.Lock()
		defaultLim = prev
		defaultMu.Unlock()
	}
}

// RenderTimeout is the bounded per-render deadline this limiter enforces.
func (l *Limiter) RenderTimeout() time.Duration { return l.renderTimeout }

// renderFunc is the signature of a single chromedp render. The deadline is
// pre-applied to ctx by Do; the renderer should respect ctx.
type renderFunc func(ctx context.Context) ([]byte, error)

// Do acquires a render slot (waiting up to queueWait), then runs fn under a
// context bounded by renderTimeout. The requester and tenant whose shares the
// render counts against are read from ctx. It returns one of:
//
//   - the rendered bytes + nil on success;
//   - ErrQueueSaturated if no slot freed within queueWait, or at once if the
//     requester or their tenant already has its share of the queue;
//   - ErrRenderDeadline if fn did not finish within renderTimeout because the
//     render context's deadline elapsed;
//   - the parent ctx's error if the CALLER's context was cancelled while
//     waiting or rendering (client disconnect / upstream deadline); a render
//     that failed then has its own error logged here;
//   - whatever non-deadline error fn returned otherwise (e.g. the renderer's
//     ErrChromeUnavailable, which the handler also maps to 503).
//
// The deadline classification is by the RENDER context: if fn returns an error
// AND the render context is past its deadline while the parent is not, the
// result is ErrRenderDeadline regardless of how chromedp wrapped the
// underlying context.DeadlineExceeded. This is the deterministic mapping that
// makes a slow/contended chrome degrade to 503 instead of 500 (AC-1).
func (l *Limiter) Do(ctx context.Context, fn renderFunc) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	release, err := l.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	renderCtx, cancel := context.WithTimeout(ctx, l.renderTimeout)
	defer cancel()

	start := time.Now()
	buf, err := fn(renderCtx)
	if err == nil {
		return buf, nil
	}

	// Classify a deadline. If the parent caller was cancelled, surface that
	// (client disconnect / upstream deadline) untouched. Otherwise, if the
	// bounded render context elapsed, this is the graceful render-deadline
	// path → ErrRenderDeadline (503), NOT a 500.
	if ctx.Err() != nil {
		logAbandoned(ctx, err, time.Since(start))
		return nil, ctx.Err()
	}
	if renderCtx.Err() != nil {
		return nil, ErrRenderDeadline
	}
	return nil, err
}

// logAbandoned records a render that failed after its caller had gone. Do
// returns the caller's error then, which handlers answer without logging, so
// this is the only trace of what the renderer said (#3304). An err that is
// only the cancellation is a closed tab, logged at INFO: a long elapsed time
// there is what shows a hanging chrome. Anything else is chrome's own failure.
func logAbandoned(ctx context.Context, err error, elapsed time.Duration) {
	level := slog.LevelWarn
	if errors.Is(err, ctx.Err()) {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "pdf render abandoned by caller",
		"error", err.Error(),
		"elapsed", elapsed,
	)
}

// WarnIgnoredSettings logs each ATLAS_PDF_RENDER_* variable that is set to a
// value the limiter does not use, and so takes the default for. The server
// calls it at startup; Default itself is built on the first export.
func WarnIgnoredSettings(logger *slog.Logger) {
	atLeast := func(floor int) func(string) bool {
		return func(v string) bool { _, ok := intAtLeast(v, floor); return ok }
	}
	for _, s := range []struct {
		name, want string
		valid      func(string) bool
	}{
		{envRenderTimeout, "a positive duration such as 90s", func(v string) bool { _, ok := positiveDuration(v); return ok }},
		{envQueueWait, "a duration such as 15s", func(v string) bool { _, err := time.ParseDuration(v); return err == nil }},
		{envMaxConcurrency, "an integer, 1 or more", atLeast(1)},
		{envMaxPerPerson, "an integer, 1 or more", atLeast(1)},
		{envMaxPerTenant, "an integer, 1 or more", atLeast(1)},
		{envQueuePerPerson, "an integer, 0 or more", atLeast(0)},
		{envQueuePerTenant, "an integer, 0 or more", atLeast(0)},
	} {
		if v := os.Getenv(s.name); v != "" && !s.valid(v) {
			logger.Warn("pdfrender: ignoring invalid env value; using default",
				"key", s.name, "value", v, "want", s.want)
		}
	}
}

func positiveDuration(v string) (time.Duration, bool) {
	d, err := time.ParseDuration(v)
	return d, err == nil && d > 0
}

func envRenderTimeoutValue() time.Duration {
	if d, ok := positiveDuration(os.Getenv(envRenderTimeout)); ok {
		return d
	}
	return DefaultRenderTimeout
}

func envMaxConcurrencyValue() int {
	return envIntAtLeast(envMaxConcurrency, 1, DefaultMaxConcurrency)
}

func envQueueWaitValue() time.Duration {
	if v := os.Getenv(envQueueWait); v != "" {
		// A valid duration (including 0 / negative → fail-fast) is honored.
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return DefaultQueueWait
}
