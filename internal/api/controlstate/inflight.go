package controlstate

import (
	"context"
	"sync"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// maxExplainInFlight is the most explanations one principal may run at once;
// perPrincipal lowers it for a small pool.
// Each holds a pooled connection for up to Explain's budget, and the pool is
// pgx's default, max(4, CPUs), so one principal may not take it all.
const maxExplainInFlight = 2

// explainTotal is how many explanations may run at once in all, for a pool of
// maxConns: half of it, so that other requests still find a connection.
func explainTotal(maxConns int32) int { return max(1, int(maxConns)/2) }

// perPrincipal keeps one principal below the overall limit, so that it cannot
// hold every slot; with an overall limit of 1 that cannot be helped.
func (f *inFlight) perPrincipal() int {
	if f.limit == 0 {
		return maxExplainInFlight
	}
	return max(1, min(maxExplainInFlight, f.limit-1))
}

// inFlight counts running explanations by principal and in all. The zero value
// is ready and has no overall limit.
type inFlight struct {
	mu    sync.Mutex
	n     map[string]int
	all   int
	limit int // overall; 0 is none
}

// acquire takes one of key's slots; release gives it back.
func (f *inFlight) acquire(key string) (release func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n[key] >= f.perPrincipal() || (f.limit > 0 && f.all >= f.limit) {
		return nil, false
	}
	if f.n == nil {
		f.n = map[string]int{}
	}
	f.n[key]++
	f.all++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.all--
		if f.n[key]--; f.n[key] <= 0 {
			delete(f.n, key)
		}
	}, true
}

func explainKey(ctx context.Context) string {
	key, _ := tenancy.TenantFromContext(ctx)
	if cred, ok := authctx.CredentialFromContext(ctx); ok {
		key += "/" + credstore.PrincipalOf(cred)
	}
	return key
}
