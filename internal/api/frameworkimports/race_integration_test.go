//go:build integration

package frameworkimports_test

// #3435: a scope, audit period, mapping, control import or control written
// while its framework, or that one version of it, is being removed is refused
// with a 4xx, and nothing is left behind.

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
		// sheet, when set, is uploaded as a file instead of body.
		sheet string
		// frameworkOnly: the write names the framework by slug, so removing
		// one of its versions does not touch it.
		frameworkOnly bool
	}{
		{
			name: "scope", path: "/v1/framework-scopes", table: "framework_scopes",
			status: http.StatusConflict, says: "framework version no longer exists",
			body: func(_, versionID string) map[string]any {
				return map[string]any{"framework_version_id": versionID, "name": "s", "predicate": map[string]any{"op": "true"}}
			},
		},
		{
			name: "audit period", path: "/v1/audit-periods", table: "audit_periods",
			status: http.StatusConflict, says: "framework version no longer exists",
			body: func(_, versionID string) map[string]any {
				return map[string]any{
					"framework_version_id": versionID, "name": "p",
					"period_start": now.AddDate(0, -3, 0).Format(time.RFC3339), "period_end": now.Format(time.RFC3339),
				}
			},
		},
		{
			name: "mapping", path: overlayPath, table: "fw_to_scf_overlay_edges",
			status: http.StatusConflict, says: "framework version no longer exists",
			body: func(slug, _ string) map[string]any {
				m := mapping(slug, "A.1", scfreleasetest.ReleaseB, "IAC-06")
				m["framework_version"] = e.scalar(t, `SELECT max(v.version) FROM framework_versions v JOIN frameworks f ON f.id = v.framework_id WHERE f.slug = $1`, slug)
				return m
			},
		},
		{
			name: "control import", path: "/v1/controls/imports", table: "control_import_batches",
			status: http.StatusConflict, says: "framework version no longer exists",
			sheet: "Control ID,Title,Description,Tested Under\nORG-1,One,Does one thing.,A.1\n",
		},
		{
			// The control upload handler's 409 for the database's refusal.
			name: "control upload", path: "/v1/controls:upload-bundle", table: "controls",
			status: http.StatusConflict, says: "removed while this control was being saved",
			frameworkOnly: true,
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
		for _, one := range []bool{false, true} {
			if one && c.frameworkOnly {
				continue
			}
			what := "framework"
			if one {
				what = "version"
			}
			t.Run(c.name+"/"+what+" removed", func(t *testing.T) {
				name := "Gone " + c.name + " " + what
				id, versionID := e.own(t, a.grc, name, "1")
				remove, target := `DELETE FROM frameworks WHERE id = $1`, id
				if one {
					// The current version goes; the framework stays.
					_, versionID = e.own(t, a.admin, name, "2")
					remove, target = `DELETE FROM framework_versions WHERE id = $1`, versionID
				}
				slug := e.scalar(t, `SELECT slug FROM frameworks WHERE id = $1`, id)
				var body map[string]any
				if c.body != nil {
					body = c.body(slug, versionID)
				}
				removal, err := e.migrate.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = removal.Rollback(ctx) }()
				var pid int
				if err := removal.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				if _, err := removal.Exec(ctx, remove, target); err != nil {
					t.Fatal(err)
				}
				done := make(chan response, 1)
				go func() {
					if c.sheet != "" {
						done <- e.upload(t, c.path, a.admin, "c.csv", []byte(c.sheet), map[string]string{"framework": slug})
						return
					}
					done <- e.json(t, c.path, a.admin, body)
				}()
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
}
