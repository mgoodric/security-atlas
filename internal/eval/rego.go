// rego.go — Rego evidence-query evaluation in a capabilities-restricted OPA
// sandbox.
//
// A control bundle's `evidence_queries[]` (slice 009) may declare a Rego
// expression over the evidence ledger. When the engine evaluates such a
// control it runs the query here. The sandbox contract:
//
//   - The ONLY input is {records: [{result, observed_at}, ...]} — the
//     in-window evidence records for that (control, scope_cell), with
//     observed_at as an RFC 3339 timestamp. No payload, no DB handle, no
//     other-tenant data, nothing else reaches the policy (ADR 0028).
//   - No rego.Store, no rego.Function.
//   - time.now_ns() is the engine's evaluation instant, passed with
//     rego.EvalTime (the as-of instant for a replay, the case's pinned
//     instant for a bundle test), never the wall clock (#2890, #2911).
//     observed_at is normalised to UTC.
//   - The capability set is restricted via evalSandboxCapabilities() so the
//     network / runtime / introspection builtins (http.send, net.*,
//     opa.runtime, ...) are not even compilable. A query referencing one
//     fails at PrepareForEval — COMPILE time — not merely at eval time.
//
// This is the same hardening slice 054 applied to custom-rego severity
// policies (internal/risk/aggrule/severity.go). A control bundle's evidence
// query is tenant-authored-adjacent content and is sandboxed identically.
package eval

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"

	"github.com/mgoodric/security-atlas/internal/eval/regocache"
)

// ErrRegoQuery wraps any failure evaluating a Rego evidence query: a compile
// error (including a reference to a stripped builtin), an evaluation error,
// or a result that is not a usable evidence_result string.
var ErrRegoQuery = errors.New("eval: rego evidence query failed")

// regoQuery is the fixed query the sandbox evaluates. A Rego evidence query
// MUST live in package `evidence.query` and assign `result` to one of
// pass | fail | na | inconclusive.
const regoQuery = "data.evidence.query.result"

// deniedRegoBuiltins are the OPA builtins a Rego evidence query must never be
// able to reach. OPA's DEFAULT capability set includes http.send,
// net.lookup_ip_addr, opa.runtime, etc. Leaving them in place would let a
// query hit the cloud metadata endpoint, do DNS exfiltration, or read the
// runtime environment. Stripping them from the capability set means a query
// referencing any of them fails at COMPILE time.
var deniedRegoBuiltins = map[string]bool{
	"http.send":          true,
	"net.lookup_ip_addr": true,
	"opa.runtime":        true,
	"rego.parse_module":  true,
	"trace":              true,
	"print":              true,
	// Recurses without checking for cancellation, so it would outlive
	// regoEvalTimeout (#3227).
	"graph.reachable_paths": true,
}

// evalSandboxCapabilities returns an OPA capability set with every network /
// runtime / introspection builtin removed. The structural half of the
// sandbox guarantee — the input shape is the other half.
func evalSandboxCapabilities() *ast.Capabilities {
	caps := ast.CapabilitiesForThisVersion()
	filtered := make([]*ast.Builtin, 0, len(caps.Builtins))
	for _, b := range caps.Builtins {
		if deniedRegoBuiltins[b.Name] {
			continue
		}
		filtered = append(filtered, b)
	}
	caps.Builtins = filtered
	return caps
}

// regoInputRecord is one in-window evidence record as the Rego policy sees
// it. Deliberately minimal — the policy gets the result enum and the
// observation time, and nothing that could identify another tenant's data.
// Payload checks belong in SQL (ADR 0028 decision 2), so no payload field is
// copied here.
type regoInputRecord struct {
	Result     string    `json:"result"`
	ObservedAt time.Time `json:"observed_at"`
}

// evidenceQueryModuleName is the fixed module name passed to OPA. Kept as
// a const so it participates in the cache key deterministically — every
// evalRegoQuery call uses the same module name, so the key varies only
// with the policy text + capabilities.
const evidenceQueryModuleName = "evidence_query.rego"

// defaultRegoCache caches compiled evidence-query policies across
// evalRegoQuery calls. Package-level because the engine factory pattern
// (NewEngineFactory) constructs a fresh Engine per evaluation; a
// per-Engine cache would never warm. Slice 332 audit F-OPA-1 closure.
//
// Cache lifetime = process lifetime. Bounded in practice by the active
// control population (~200 at v1 scale per slice doc 377 Notes #1); an
// LRU eviction policy is a v2 add-on if custom-control authoring grows
// the policy population unbounded.
var defaultRegoCache = regocache.New()

// regoEvalTimeout bounds one Rego evidence query, compile included, matching
// sqlStatementTimeout and jsonPathEvalTimeout (#3227). The upload dry run uses
// an empty ledger, so it cannot catch a module that only runs away on records.
const regoEvalTimeout = 5 * time.Second

// evalRegoQuery compiles and evaluates a Rego evidence query against the
// in-window records. Returns the policy's `result` assignment as a string.
//
// SANDBOX CONTRACT (see package doc): input is ONLY {records: [...]}, no
// store, no custom functions, capability set restricted so network/runtime
// builtins fail at compile time.
//
// PERFORMANCE: the compiled query is cached in defaultRegoCache keyed by
// (policy text || capability fingerprint). The first call for a given
// (policy, capabilities) pair compiles via PrepareForEval; subsequent
// calls re-use the cached *rego.PreparedEvalQuery. Closes slice 332
// audit F-OPA-1.
func evalRegoQuery(ctx context.Context, policy string, records []inWindowRecord, evaluatedAt time.Time) (string, error) {
	if policy == "" {
		return "", unevaluable(fmt.Errorf("%w: policy is empty", ErrRegoQuery))
	}
	ctx, cancel := context.WithTimeout(ctx, regoEvalTimeout)
	defer cancel()

	q, err := defaultRegoCache.GetOrPrepare(ctx, policy, evalSandboxCapabilities(), regoQuery, evidenceQueryModuleName)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", timedOut(fmt.Errorf("%w: compile: timed out after %s", ErrRegoQuery, regoEvalTimeout))
		}
		err = fmt.Errorf("%w: compile: %v", ErrRegoQuery, err)
		if ctx.Err() != nil {
			// Preparing was cut short, not refused: a retry may compile.
			return "", err
		}
		return "", unevaluable(err)
	}

	inRecs := make([]regoInputRecord, len(records))
	for i, r := range records {
		inRecs[i] = regoInputRecord{Result: r.result, ObservedAt: r.observedAt.UTC()}
	}
	input := map[string]interface{}{"records": inRecs}

	rs, err := q.Eval(ctx, rego.EvalInput(input), rego.EvalTime(evaluatedAt))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", timedOut(fmt.Errorf("%w: timed out after %s", ErrRegoQuery, regoEvalTimeout))
		}
		return "", fmt.Errorf("%w: eval: %v", ErrRegoQuery, err)
	}
	if len(rs) == 0 || len(rs[0].Expressions) == 0 {
		return "", unevaluable(fmt.Errorf("%w: policy did not assign `result`", ErrRegoQuery))
	}

	s, ok := rs[0].Expressions[0].Value.(string)
	if !ok {
		return "", unevaluable(fmt.Errorf("%w: result is %T, want a string", ErrRegoQuery, rs[0].Expressions[0].Value))
	}
	switch s {
	case ResultPass, ResultFail, ResultNA, ResultInconclusive:
		return s, nil
	default:
		return "", unevaluable(fmt.Errorf("%w: result %q is not one of pass|fail|na|inconclusive", ErrRegoQuery, s))
	}
}
