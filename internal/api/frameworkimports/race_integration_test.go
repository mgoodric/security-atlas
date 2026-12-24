//go:build integration

package frameworkimports_test

// #3435: a scope, audit period, mapping or control written while its
// framework is being removed is refused with a 4xx, and nothing is left
// behind.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgoodric/security-atlas/internal/scfrelease/scfreleasetest"
)

// waitBlockedBy returns once some other backend waits on a lock pid holds.
func (e env) waitBlockedBy(t *testing.T, pid int, done <-chan response) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case r := <-done:
			t.Fatalf("the request did not wait for the open removal: %d %s", r.status, r.raw)
		case <-time.After(20 * time.Millisecond):
		}
		if e.scalar(t, `SELECT count(*)::text FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, pid) != "0" {
			return
		}
	}
	t.Fatal("the request never waited for the open removal")
}

func TestFrameworkManage_CreatedWhileBeingRemoved(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	ctx := context.Background()
	scfreleasetest.LoadAB(t, e.migrate)
	now := time.Now().UTC()

	cases := []struct {
		name, path, table string
		status            int
		says              string
		body              func(slug, versionID string) map[string]any
	}{
		{
			name: "scope", path: "/v1/framework-scopes", table: "framework_scopes",
			status: http.StatusConflict, says: "this framework was removed meanwhile",
			body: func(_, versionID string) map[string]any {
				return map[string]any{"framework_version_id": versionID, "name": "s", "predicate": map[string]any{"op": "true"}}
			},
		},
		{
			name: "audit period", path: "/v1/audit-periods", table: "audit_periods",
			status: http.StatusConflict, says: "this framework was removed meanwhile",
			body: func(_, versionID string) map[string]any {
				return map[string]any{
					"framework_version_id": versionID, "name": "p",
					"period_start": now.AddDate(0, -3, 0).Format(time.RFC3339), "period_end": now.Format(time.RFC3339),
				}
			},
		},
		{
			name: "mapping", path: overlayPath, table: "fw_to_scf_overlay_edges",
			status: http.StatusConflict, says: "this framework was removed meanwhile",
			body: func(slug, _ string) map[string]any {
				return mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")
			},
		},
		{
			// The control upload handler's 409 for the database's refusal.
			name: "control upload", path: "/v1/controls:upload-bundle", table: "controls",
			status: http.StatusConflict, says: "removed while this control was being saved",
			body: func(slug, _ string) map[string]any {
				return map[string]any{"manifest_yaml": `bundle_schema_version: "1"
bundle_id: removed_under_me
title: Removed under me
scf_anchor_id: IAC-06
scf_release: ` + scfreleasetest.ReleaseB + `
implementation_type: manual_attested
external_refs:
  - system: ` + slug + `
    kind: tested_under
    id: A.1
`}
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, versionID := e.own(t, a.grc, "Gone "+c.name, "1")
			slug := e.scalar(t, `SELECT slug FROM frameworks WHERE id = $1`, id)
			removal, err := e.migrate.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = removal.Rollback(ctx) }()
			var pid int
			if err := removal.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := removal.Exec(ctx, `DELETE FROM frameworks WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			done := make(chan response, 1)
			go func() { done <- e.json(t, c.path, a.admin, c.body(slug, versionID)) }()
			e.waitBlockedBy(t, pid, done)
			if err := removal.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if r := <-done; r.status != c.status || !strings.Contains(r.raw, c.says) || strings.Contains(r.raw, "SQLSTATE") {
				t.Errorf("create after the removal: %d %s, want %d saying %q", r.status, r.raw, c.status, c.says)
			}
			if n := e.count(t, a.id, c.table); n != 0 {
				t.Errorf("%s keeps %d row(s)", c.table, n)
			}
		})
	}
}
