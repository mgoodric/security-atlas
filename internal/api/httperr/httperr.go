// Package httperr is the slice 367 shared helper for emitting generic
// 5xx HTTP responses without leaking err.Error() text to the client.
//
// The package replaces the in-package writeJSON/writeError patterns that
// were previously reflecting raw error text into the JSON body. Those
// patterns are CWE-209 hazards: pgx errors carry table/column/constraint
// names, filesystem errors carry paths, library-internal errors carry
// version hints — all useful for an attacker mapping the deployment.
//
// Usage from a handler:
//
//	rows, err := h.store.List(ctx)
//	if err != nil {
//	    httperr.WriteInternal(w, r, "list rows", err)
//	    return
//	}
//
// What the helper does:
//
//  1. Resolves a request ID — either from the context (set by
//     requestidmw.Middleware) or by minting a fresh UUIDv4. The client
//     always sees a non-empty ID so operators can pivot from a bug
//     report to the slog log line.
//  2. Emits a slog.Error log line with request_id, op, http method/path,
//     and the full err.Error() — P0-367-2 requires we never weaken
//     server-side logging.
//  3. Writes the response with Content-Type application/json, status 500,
//     X-Request-Id header, and a JSON body of exactly:
//     {"error":"internal error","request_id":"<id>"}.
//
// The helper writes status 500 by design. Handlers needing a different
// 5xx code (e.g. 502 Bad Gateway when a downstream connector failed)
// should call WriteStatus instead.
//
// Slice 367 — security audit M-2 (CWE-209).
package httperr

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/requestidmw"
)

// genericInternalMessage is the single client-facing string for every
// 5xx returned through this helper. Concrete error detail goes to the
// slog log keyed by request_id.
const genericInternalMessage = "internal error"

// WriteInternal emits a generic 500 response and logs the full error
// server-side. See package doc for invariants.
func WriteInternal(w http.ResponseWriter, r *http.Request, op string, err error) {
	WriteStatus(w, r, http.StatusInternalServerError, op, err)
}

// StatusClientClosedRequest is nginx's 499: the client left before the
// answer. net/http has no name for it.
const StatusClientClosedRequest = 499

// ClientGone reports whether err is the request's own cancellation: the client
// went away, which is not a server fault. If so it answers 499, for metrics
// and traces only, and logs nothing. A context.Canceled while the request is
// still live came from somewhere else, so it returns false and the caller
// reports it as usual (#3281).
func ClientGone(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, context.Canceled) || !errors.Is(r.Context().Err(), context.Canceled) {
		return false
	}
	w.WriteHeader(StatusClientClosedRequest)
	return true
}

// WriteCodedStatus emits a generic 5xx response with a stable machine code.
// The code is branchable by clients; the human-facing error string remains
// generic and concrete failure detail still only appears in the server log.
func WriteCodedStatus(w http.ResponseWriter, r *http.Request, status int, op string, err error, code string) {
	writeStatus(w, r, status, op, err, code)
}

// WriteStatus is identical to WriteInternal but lets the caller pick a
// non-500 5xx status (e.g. 502 Bad Gateway for downstream-fetch failures
// in the adminsso discovery flow). The client-facing body is the same
// generic shape regardless of status code.
//
// Callers MUST NOT pass a non-5xx status here — the helper exists to
// genericise 5xx responses and would mis-label the client experience
// if used for 4xx. (Enforced at runtime: a non-5xx status falls through
// to 500 with a slog.Warn so the bug surfaces in logs.)
func WriteStatus(w http.ResponseWriter, r *http.Request, status int, op string, err error) {
	writeStatus(w, r, status, op, err, "")
}

func writeStatus(w http.ResponseWriter, r *http.Request, status int, op string, err error, code string) {
	if status < 500 || status > 599 {
		slog.Warn("httperr.WriteStatus called with non-5xx status; coercing to 500",
			slog.Int("requested_status", status),
			slog.String("op", op),
		)
		status = http.StatusInternalServerError
	}

	id := requestidmw.RequestIDFromContext(r.Context())
	if id == "" {
		// Fall back to a freshly-minted UUID when the middleware isn't
		// in the chain (e.g. integration tests calling handlers
		// directly). The client always sees a non-empty ID.
		id = uuid.NewString()
	}

	logCause(r, id, status, op, err)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(requestidmw.HeaderName, id)
	w.WriteHeader(status)
	body := map[string]string{
		"error":      genericInternalMessage,
		"request_id": id,
	}
	if code != "" {
		body["code"] = code
	}
	_ = json.NewEncoder(w).Encode(body)
}

// LogCause records the cause of a 5xx whose body the caller writes itself,
// because its message says more than "internal error", or of a failure after
// the response started, where status is the one already sent. The log line is
// the one WriteStatus emits.
func LogCause(r *http.Request, status int, op string, err error) {
	logCause(r, requestidmw.RequestIDFromContext(r.Context()), status, op, err)
}

// ActivityReason returns the reason an activity-log row stores for a server
// failure: fixed text naming the request ID, never the cause, which belongs
// in the server log. The returned request carries that ID, so log and answer
// with it, not with r.
func ActivityReason(r *http.Request) (*http.Request, string) {
	id := requestidmw.RequestIDFromContext(r.Context())
	if id == "" {
		id = uuid.NewString()
		r = r.WithContext(requestidmw.WithRequestID(r.Context(), id))
	}
	return r, genericInternalMessage + " (request_id " + id + ")"
}

// logCause writes the server-side line. It carries the full error text: this
// is the trace operators search when a user reports the request ID.
func logCause(r *http.Request, id string, status int, op string, err error) {
	method := ""
	path := ""
	if r != nil {
		method = r.Method
		if r.URL != nil {
			path = r.URL.Path
		}
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	slog.Error("internal handler error",
		slog.String("request_id", id),
		slog.String("op", op),
		slog.String("method", method),
		slog.String("path", path),
		slog.Int("status", status),
		slog.String("error", errText),
	)
}
