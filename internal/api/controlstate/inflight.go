package controlstate

import (
	"context"
	"sync"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// maxExplainInFlight is how many explanations one principal may run at once.
// Each holds a pooled connection for up to Explain's budget, and the pool is
// pgx's default, max(4, CPUs), so one principal may not take it all.
const maxExplainInFlight = 2

// inFlight counts running explanations by principal. The zero value is ready.
type inFlight struct {
	mu sync.Mutex
	n  map[string]int
}

// acquire takes one of key's slots; release gives it back.
func (f *inFlight) acquire(key string) (release func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n[key] >= maxExplainInFlight {
		return nil, false
	}
	if f.n == nil {
		f.n = map[string]int{}
	}
	f.n[key]++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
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
