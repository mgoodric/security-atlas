package eval

import "time"

// SetAsOf fixes the reference time of an evaluator that has a window.
func SetAsOf(e Evaluator, asOf time.Time) {
	switch v := e.(type) {
	case *criticalFindingsSLAEvaluator:
		v.asOf = &asOf
	case *exceptionExpirationRunwayEvaluator:
		v.asOf = &asOf
	case *policyAttestationRateEvaluator:
		v.asOf = &asOf
	default:
		panic("SetAsOf: evaluator has no window: " + e.Name())
	}
}
