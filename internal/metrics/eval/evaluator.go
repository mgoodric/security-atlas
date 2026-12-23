// Package eval ships the 8 starter computed-metric evaluators for the
// slice-076 metrics catalog. Each evaluator is a small Go function over
// existing primitives (control_evaluations, risks, policy_acknowledgments,
// audit_periods, exceptions, vendors, audit_notes). The 15-minute cron
// in internal/metrics/scheduler iterates each tenant × each registered
// evaluator and persists the result to metric_observations.
//
// All evaluators share the same signature so the scheduler can call them
// uniformly. The tenant travels on ctx (tenancy.WithTenant); evaluators do
// NOT take tenant ids in their parameters (P0-A6 in the slice doc). Each
// read runs in its own transaction with the tenant GUC set from ctx, through
// tenantDB or a store that does the same, so RLS scopes it.
package eval

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/freshness"
)

// Result is one evaluator's per-tenant output. Dimensions carry any
// per-framework / per-severity / per-category breakdown the evaluator
// wishes to expose. A nil/empty Dimensions map means "no breakdown".
type Result struct {
	Value      float64
	Dimensions map[string]string
}

// The empty marker. An evaluator whose inputs are absent (no rows to
// measure) returns noData: Dimensions["sample"] = SampleEmpty plus a
// one-line NoDataReasonKey the metrics UI shows in place of a value. The
// Value is 0 and carries no meaning; consumers must check the marker
// before reading it, so "no findings" never renders as a 100% pass or a
// 0% fail (#2064).
const (
	SampleKey       = "sample"
	SampleEmpty     = "empty"
	NoDataReasonKey = "no_data_reason"
)

// noData builds the empty-marked Result. extra carries any context
// dimensions (window_days, v1_degraded) the evaluator still wants to
// expose; it must not set the marker keys.
func noData(reason string, extra map[string]string) Result {
	dims := make(map[string]string, len(extra)+2)
	for k, v := range extra {
		dims[k] = v
	}
	dims[SampleKey] = SampleEmpty
	dims[NoDataReasonKey] = reason
	return Result{Value: 0, Dimensions: dims}
}

// IsNoData reports whether r carries the empty marker.
func (r Result) IsNoData() bool { return r.Dimensions[SampleKey] == SampleEmpty }

// Evaluator is the uniform interface every starter evaluator implements.
// The interface stays narrow (Name + Compute) to keep the registry small.
type Evaluator interface {
	Name() string
	Compute(ctx context.Context) (Result, error)
}

// Registry is a set of registered evaluators, keyed by Name(). The catalog
// loader's EvaluatorRegistry interface (`Has(name) bool`) is satisfied via
// the Has method below — Registry doubles as the loader-validation source.
type Registry struct {
	pool       *pgxpool.Pool
	evaluators map[string]Evaluator
}

// NewRegistry constructs a Registry with the supplied app-role pool.
// Every starter evaluator reads through the same pool, one tenant-scoped
// transaction per read.
func NewRegistry(pool *pgxpool.Pool) *Registry {
	r := &Registry{
		pool:       pool,
		evaluators: make(map[string]Evaluator),
	}
	r.registerStarters()
	return r
}

// registerStarters wires the starter evaluators. Adding a
// new evaluator requires (a) a new file in this package implementing the
// interface, (b) a r.register(...) call here, AND (c) a corresponding
// catalog YAML entry with compute_evaluator matching Name().
func (r *Registry) registerStarters() {
	db := tenantDB{pool: r.pool}
	fresh := freshness.NewStore(r.pool)
	r.register(&programEffectivenessEvaluator{db: db})
	r.register(&evidenceFreshnessPctEvaluator{freshness: fresh})
	r.register(&auditReadinessScoreEvaluator{db: db, freshness: fresh})
	r.register(&openRiskFinancialExposureEvaluator{db: db})
	r.register(&policyAttestationRateEvaluator{db: db})
	r.register(&trainingCompletionRateEvaluator{db: db})
	r.register(&vendorRiskConcentrationEvaluator{db: db})
	r.register(&exceptionExpirationRunwayEvaluator{db: db})
	r.register(&criticalFindingsSLAEvaluator{db: db})
}

func (r *Registry) register(e Evaluator) {
	r.evaluators[e.Name()] = e
}

// Has reports whether name is registered. Satisfies the catalog
// loader's EvaluatorRegistry interface.
func (r *Registry) Has(name string) bool {
	_, ok := r.evaluators[name]
	return ok
}

// Get returns the evaluator by name, or nil + false if unregistered.
func (r *Registry) Get(name string) (Evaluator, bool) {
	e, ok := r.evaluators[name]
	return e, ok
}

// Names returns the registered evaluator names in deterministic order
// (sorted) so logs and tests are reproducible.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.evaluators))
	for n := range r.evaluators {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
