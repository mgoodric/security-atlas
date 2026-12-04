package exception

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// The sweep policy's DELETE interval is spelled in SQL, IdempotencyWindow
// in Go. If either changes alone, the app role could delete keys that still
// replay, or the sweep could stop deleting (#2803). This reads the policy
// text and asserts the two agree.
//
// This unit test only reads the one migration file, so it runs without a
// database and names the file to edit. It cannot see a later migration that
// recreates the policy; TestIdempotencyWindowMatchesAppliedSweepPolicy
// (idempotency_window_integration_test.go) checks the policy as applied.
func TestIdempotencySweepPolicyMatchesIdempotencyWindow(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "migrations", "sql",
		"20261274000000_exception_idempotency_keys_sweep.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read sweep migration: %v", err)
	}
	m := regexp.MustCompile(`created_at\s*<=\s*now\(\)\s*-\s*interval\s*'(\d+)\s+hours'`).FindSubmatch(raw)
	if m == nil {
		t.Fatalf("no `created_at <= now() - interval 'N hours'` in %s", path)
	}
	hours, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatalf("parse hours %q: %v", m[1], err)
	}
	if got := time.Duration(hours) * time.Hour; got != IdempotencyWindow {
		t.Fatalf("sweep policy interval in %s is %v, IdempotencyWindow is %v; change both together", path, got, IdempotencyWindow)
	}
}
