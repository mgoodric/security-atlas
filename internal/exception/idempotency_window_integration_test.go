//go:build integration

// #3137: the sweep policy's DELETE interval is spelled in SQL,
// IdempotencyWindow in Go. If either changes alone, the app role could
// delete keys that still replay, or the sweep could stop deleting (#2803).
// This reads the policy as the database holds it after every migration has
// run, so a later migration that recreates tenant_delete is caught too.

package exception_test

import (
	"context"
	"regexp"
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/exception"
)

func TestIdempotencyWindowMatchesAppliedSweepPolicy(t *testing.T) {
	pool := dbtest.NewAppPool(t) // pg_policies is readable by any role
	ctx := context.Background()

	var qual string
	if err := pool.QueryRow(ctx, `
		SELECT qual FROM pg_policies
		WHERE schemaname = 'public'
		  AND tablename = 'exception_idempotency_keys'
		  AND policyname = 'tenant_delete'`).Scan(&qual); err != nil {
		t.Fatalf("read applied tenant_delete policy: %v", err)
	}
	// pg_policies renders the interval literal canonically, e.g.
	// `(created_at <= (now() - '24:00:00'::interval))`.
	m := regexp.MustCompile(`created_at\s*<=\s*\(now\(\)\s*-\s*'([^']+)'::interval\)`).FindStringSubmatch(qual)
	if m == nil {
		t.Fatalf("no `created_at <= now() - '<interval>'` in applied policy qual: %s", qual)
	}
	// Let Postgres convert the literal to seconds rather than parsing it here.
	var policySeconds float64
	if err := pool.QueryRow(ctx, `SELECT extract(epoch FROM $1::interval)::float8`, m[1]).Scan(&policySeconds); err != nil {
		t.Fatalf("convert policy interval %q: %v", m[1], err)
	}
	if want := exception.IdempotencyWindow.Seconds(); policySeconds != want {
		t.Fatalf("applied sweep policy interval is %vs (%q), IdempotencyWindow is %vs; change both together",
			policySeconds, m[1], want)
	}
}
