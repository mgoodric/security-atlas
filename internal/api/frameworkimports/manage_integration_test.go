//go:build integration

// #3327 — rename or remove an uploaded framework: two tenants, the app role,
// the assembled router with authz attached.
package frameworkimports_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/control"
)

func (e env) rename(t *testing.T, bearer, id, name string) response {
	t.Helper()
	return e.do(t, http.MethodPatch, "/v1/frameworks/"+id, bearer, "application/json",
		strings.NewReader(`{"name":"`+name+`"}`))
}

func (e env) preview(t *testing.T, bearer, path string) response {
	t.Helper()
	return e.do(t, http.MethodPost, path+"/removal", bearer, "", nil)
}

// remove previews and then removes, restating confirm. A preview that is
// refused leaves no digest, and the removal answers for itself.
func (e env) remove(t *testing.T, bearer, path, confirm string) response {
	t.Helper()
	digest, _ := e.preview(t, bearer, path).body["digest"].(string)
	return e.removeShown(t, bearer, path, confirm, digest)
}

func (e env) removeShown(t *testing.T, bearer, path, confirm, digest string) response {
	t.Helper()
	q := url.Values{"confirm": {confirm}, "digest": {digest}}
	return e.do(t, http.MethodDelete, path+"?"+q.Encode(), bearer, "", nil)
}

// own uploads name at version and returns the framework and version ids.
func (e env) own(t *testing.T, bearer, name, version string) (string, string) {
	t.Helper()
	r := e.add(t, bearer, name, version)
	if r.status != http.StatusCreated {
		t.Fatalf("add %s %s: %d %s", name, version, r.status, r.raw)
	}
	return r.body["framework_id"].(string), r.body["framework_version_id"].(string)
}

func (e env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.migrate.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %s: %v", sql, err)
	}
}

func (e env) scalar(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := e.migrate.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("query %s: %v", sql, err)
	}
	return s
}

const insertControl = `INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id, external_refs)
	VALUES ($1, $2, $3, 'x', 'manual_attested', $4, jsonb_build_array(jsonb_build_object('kind', 'tested_under', 'system', $5::text, 'id', 'A.1')))`

func (e env) testedUnder(t *testing.T, tenant, title, slug string) {
	t.Helper()
	e.exec(t, insertControl, uuid.New(), tenant, title, uuid.NewString(), slug)
	t.Cleanup(func() {
		_, _ = e.migrate.Exec(context.Background(), `DELETE FROM controls WHERE tenant_id = $1`, tenant)
	})
}

// A control in the in-use list is named by the organisation's own ID (#3344).
func TestFrameworkManage_InUseNamesTheControlsOwnID(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	id, _ := e.own(t, a.grc, "Own Ids", "1")
	e.testedUnder(t, a.id, "Door locks", "org-own-ids")
	e.exec(t, `UPDATE controls SET external_refs = external_refs ||
		'[{"system":"organisation","kind":"reference","id":"ACME-7"}]'::jsonb WHERE tenant_id = $1`, a.id)
	if p := e.preview(t, a.grc, "/v1/frameworks/"+id); !strings.Contains(p.raw, `"ACME-7 — Door locks"`) {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
}

func TestFrameworkManage_RenameThenRemove(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	id, ver := e.own(t, a.grc, "Huose Rules", "1")

	if r := e.rename(t, a.grc, id, "House Rules"); r.status != http.StatusNoContent {
		t.Fatalf("rename: %d %s", r.status, r.raw)
	}
	if got := e.scalar(t, `SELECT name || '|' || slug FROM frameworks WHERE id = $1`, id); got != "House Rules|org-house-rules" {
		t.Fatalf("renamed row = %q", got)
	}
	// An upload under the new name adds a version to the same framework.
	id2, ver2 := e.own(t, a.admin, "House Rules", "2")
	if id2 != id {
		t.Fatalf("upload under the new name made a second framework")
	}

	p := e.preview(t, a.grc, "/v1/frameworks/versions/"+ver2)
	if p.status != http.StatusOK || p.body["confirm"] != "2" || p.body["new_current"] != "1" ||
		p.body["whole_framework"] != false || p.body["requirements"] != float64(2) {
		t.Fatalf("version removal preview: %d %s", p.status, p.raw)
	}
	if r := e.remove(t, a.grc, "/v1/frameworks/versions/"+ver2, "House Rules"); r.status != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d %s", r.status, r.raw)
	}
	if r := e.remove(t, a.grc, "/v1/frameworks/versions/"+ver2, "2"); r.status != http.StatusNoContent {
		t.Fatalf("remove current version: %d %s", r.status, r.raw)
	}
	if got := e.scalar(t, `SELECT v.id::text || '|' || v.status::text FROM frameworks f
		JOIN framework_versions v ON v.id = f.latest_version_id WHERE f.id = $1`, id); got != ver+"|current" {
		t.Fatalf("remaining version = %q, want %s current", got, ver)
	}
	// Removing the only version removes the framework.
	if r := e.remove(t, a.admin, "/v1/frameworks/versions/"+ver, "House Rules"); r.status != http.StatusNoContent {
		t.Fatalf("remove only version: %d %s", r.status, r.raw)
	}
	for _, table := range []string{"frameworks", "framework_versions", "framework_requirements"} {
		if n := e.count(t, a.id, table); n != 0 {
			t.Errorf("%s keeps %d row(s)", table, n)
		}
	}
	got := e.scalar(t, `SELECT string_agg(action || ':' || framework_name || ':' || coalesce(previous_name, version, ''), ',' ORDER BY occurred_at)
		FROM framework_import_audit_log WHERE tenant_id = $1`, a.id)
	want := "add_framework:Huose Rules:1,rename_framework:House Rules:Huose Rules,add_version:House Rules:2," +
		"remove_version:House Rules:2,remove_framework:House Rules:1"
	if got != want {
		t.Fatalf("audit = %s\nwant    %s", got, want)
	}
	// The unified audit log reads the rows that name no version.
	window := url.Values{"kind": {"framework_import"},
		"from": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)},
		"to":   {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}
	u := e.get(t, "/v1/admin/audit-log/unified?"+window.Encode(), a.admin)
	if u.status != http.StatusOK || !strings.Contains(u.raw, "rename_framework") || !strings.Contains(u.raw, "remove_framework") {
		t.Fatalf("unified audit log: %d %s", u.status, u.raw)
	}
}

func TestFrameworkManage_RefusedWhileInUse(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	_, _, bundledVer := e.bundled(t)
	anchor := uuid.New()
	e.exec(t, `INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title) VALUES ($1, $2, 'X-1', 'x', 'x')`, anchor, bundledVer)

	seeds := []struct {
		kind, name, table string
		seed              func(t *testing.T, ver, slug string)
	}{
		{"controls", "Our control", "controls", func(t *testing.T, _, slug string) { e.testedUnder(t, a.id, "Our control", slug) }},
		{"framework_scopes", "Our scope", "framework_scopes", func(t *testing.T, ver, _ string) {
			e.exec(t, `INSERT INTO framework_scopes (id, tenant_id, framework_version_id, name, state, predicate, predicate_hash)
				VALUES ($1, $2, $3, 'Our scope', 'draft', '{"op":"true"}', 'h')`, uuid.New(), a.id, ver)
		}},
		{"audit_periods", "Our audit", "audit_periods", func(t *testing.T, ver, _ string) {
			e.exec(t, `INSERT INTO audit_periods (id, tenant_id, name, framework_version_id, period_start, period_end, created_by)
				VALUES ($1, $2, 'Our audit', $3, '2026-01-01', '2026-02-01', 'test')`, uuid.New(), a.id, ver)
		}},
		{"control_imports", "c.csv", "control_import_batches", func(t *testing.T, ver, slug string) {
			e.exec(t, `INSERT INTO control_import_batches (tenant_id, framework_slug, framework_version_id, framework_version, source_filename, source_format)
				VALUES ($1, $2, $3, '1', 'c.csv', 'csv')`, a.id, slug, ver)
		}},
		{"custom_mappings", "A.1", "fw_to_scf_overlay_edges", func(t *testing.T, ver, _ string) {
			e.exec(t, `INSERT INTO fw_to_scf_overlay_edges (tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, created_by)
				SELECT $1, id, $3, 'equal', 1, 'r', 's', 'test' FROM framework_requirements WHERE framework_version_id = $2 AND code = 'A.1'`, a.id, ver, anchor)
		}},
		{"board_packs", "2026-03-31", "board_packs", func(t *testing.T, ver, _ string) {
			e.exec(t, `INSERT INTO board_packs (id, tenant_id, period_end, content, narrative_md)
				VALUES ($1, $2, '2026-03-31', jsonb_build_object('posture', jsonb_build_array(jsonb_build_object('framework_version_id', $3::text))), 'n')`, uuid.New(), a.id, ver)
		}},
		{"board_briefs", "2026-04-30", "board_briefs", func(t *testing.T, ver, _ string) {
			e.exec(t, `INSERT INTO board_briefs (id, tenant_id, period_end, content, narrative_md)
				VALUES ($1, $2, '2026-04-30', jsonb_build_object('framework_version_id', $3::text), 'n')`, uuid.New(), a.id, ver)
		}},
	}
	// What the refusal tells the caller to do, per kind and operation.
	advice := func(kind, op string) string {
		verb := map[string]string{"rename": "rename", "remove": "remove"}[op]
		switch {
		case kind == "controls" && op == "rename":
			return "To rename it, have an admin upload each listed control's bundle again without the reference, then try again. " +
				"Or upload it under the right name, point the controls at that one, and remove this one."
		case kind == "controls":
			return "To remove it, have an admin upload each listed control's bundle again without the reference, then try again."
		case kind == "custom_mappings":
			return "To " + verb + " it, retire the custom mappings, then try again."
		}
		return "You can upload it under the right name and use that from now on. " +
			"This one stays, because the audit periods, scopes, imports or reports that used it keep pointing at it and can't be moved."
	}
	for _, s := range seeds {
		t.Run(s.kind, func(t *testing.T) {
			name := "In Use " + strings.ReplaceAll(s.kind, "_", " ")
			id, ver := e.own(t, a.grc, name, "1")
			slug := e.scalar(t, `SELECT slug FROM frameworks WHERE id = $1`, id)
			s.seed(t, ver, slug)
			t.Cleanup(func() {
				if s.table != "framework_scopes" {
					_, _ = e.migrate.Exec(context.Background(), `DELETE FROM `+s.table+` WHERE tenant_id = $1`, a.id)
				} else {
					e.exec(t, `DELETE FROM framework_scopes WHERE tenant_id = $1`, a.id)
				}
			})
			for label, r := range map[string]response{
				"rename": e.rename(t, a.grc, id, name+" renamed"),
				"remove": e.remove(t, a.grc, "/v1/frameworks/"+id, name),
			} {
				if r.status != http.StatusConflict || !strings.Contains(r.raw, `"kind":"`+s.kind+`"`) ||
					!strings.Contains(r.raw, `"`+s.name+`"`) || r.body["way_out"] != advice(s.kind, label) {
					t.Fatalf("%s: %d %s", label, r.status, r.raw)
				}
			}
			if got := e.scalar(t, `SELECT name FROM frameworks WHERE id = $1`, id); got != name {
				t.Fatalf("name changed to %q", got)
			}
		})
	}
	if got := e.scalar(t, `SELECT count(*)::text FROM framework_import_audit_log WHERE tenant_id = $1 AND action NOT LIKE 'add%'`, a.id); got != "0" {
		t.Fatalf("a refusal wrote %s audit row(s)", got)
	}
}

func TestFrameworkManage_OtherTenantsAndBundledAreNotFound(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	aID, aVer := e.own(t, a.grc, "Alpha Rules", "1")
	bID, bVer := e.own(t, b.grc, "Beta Rules", "1")
	slug, name, bundledVer := e.bundled(t)
	bundledID := e.scalar(t, `SELECT framework_id::text FROM framework_versions WHERE id = $1`, bundledVer)

	for _, c := range []struct {
		who       tenantEnv
		id, ver   string
		confirmAs string
	}{
		{a, bID, bVer, "Beta Rules"},
		{b, aID, aVer, "Alpha Rules"},
		{a, bundledID, bundledVer.String(), name},
		{b, bundledID, bundledVer.String(), name},
		{a, uuid.NewString(), uuid.NewString(), "x"},
	} {
		for label, r := range map[string]response{
			"rename":          e.rename(t, c.who.admin, c.id, "Taken Over"),
			"removal":         e.preview(t, c.who.admin, "/v1/frameworks/"+c.id),
			"version removal": e.preview(t, c.who.admin, "/v1/frameworks/versions/"+c.ver),
			"remove":          e.remove(t, c.who.admin, "/v1/frameworks/"+c.id, c.confirmAs),
			"remove version":  e.remove(t, c.who.grc, "/v1/frameworks/versions/"+c.ver, "1"),
		} {
			if r.status != http.StatusNotFound {
				t.Errorf("%s of %s: %d %s", label, c.id, r.status, r.raw)
			}
		}
	}
	// The other organisation's names are taken only for it; a bundled one
	// and the caller's own are refused.
	e.own(t, a.grc, "Gamma Rules", "1")
	for _, taken := range []string{name, slug, "gamma-rules"} {
		if r := e.rename(t, a.grc, aID, taken); r.status != http.StatusConflict {
			t.Errorf("rename to %q: %d %s", taken, r.status, r.raw)
		}
	}
	for _, who := range []string{a.viewer, a.auditor} {
		if r := e.rename(t, who, aID, "Nope"); r.status != http.StatusForbidden {
			t.Errorf("rename by a reader: %d %s", r.status, r.raw)
		}
		if r := e.remove(t, who, "/v1/frameworks/"+aID, "Alpha Rules"); r.status != http.StatusForbidden {
			t.Errorf("remove by a reader: %d %s", r.status, r.raw)
		}
	}

	// The database itself keeps the new column grant to the caller's rows.
	ctx := context.Background()
	for _, id := range []string{bundledID, bID} {
		tx, err := e.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, a.id); err != nil {
			t.Fatal(err)
		}
		tag, err := tx.Exec(ctx, `UPDATE frameworks SET name = 'Taken Over' WHERE id = $1`, id)
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("atlas_app renamed framework %s", id)
		}
		_ = tx.Rollback(ctx)
	}
	if got := e.scalar(t, `SELECT string_agg(name, ',' ORDER BY name) FROM frameworks WHERE id = ANY($1)`,
		[]string{aID, bID}); got != "Alpha Rules,Beta Rules" {
		t.Fatalf("names = %q", got)
	}
}

// appTx opens a transaction as atlas_app in tenant, as the platform writes.
func (e env) appTx(t *testing.T, tenant string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := e.app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	return tx
}

// Retired mappings, their remap history and posture targets go with the
// framework, and are named first.
func TestFrameworkManage_RemovalTakesRetiredMappingsAndTargets(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	_, _, bundledVer := e.bundled(t)
	anchor, edge, proposal := uuid.New(), uuid.New(), uuid.New()
	e.exec(t, `INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title) VALUES ($1, $2, 'X-2', 'x', 'x')`, anchor, bundledVer)
	id, ver := e.own(t, a.grc, "Retired Uses", "1")
	e.exec(t, `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, created_by, status, retirement_reason, retired_by, retired_at)
		SELECT $4, $1, id, $3, 'equal', 1, 'r', 's', 'test', 'retired', 'wrong', 'test', now()
		  FROM framework_requirements WHERE framework_version_id = $2 AND code = 'A.1'`, a.id, ver, anchor, edge)
	e.exec(t, `INSERT INTO scf_overlay_remap_proposals (id, tenant_id, overlay_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, target_framework_version_id, target_release, class, successor_scf_ids, status)
		VALUES ($1, $2, $3, $4, 'X-2', '1', $5, '2', 'unchanged', '{X-2}', 'rejected')`, proposal, a.id, edge, anchor, bundledVer)
	e.exec(t, `INSERT INTO scf_overlay_remap_decisions (tenant_id, proposal_id, decision, legacy_overlay_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, decided_by)
		VALUES ($1, $2, 'rejected', $3, $4, 'X-2', '1', 'test')`, a.id, proposal, edge, anchor)
	e.exec(t, `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by)
		VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'test')`, a.id, ver)

	p := e.preview(t, a.grc, "/v1/frameworks/"+id)
	if p.status != http.StatusOK || p.body["retired_mappings"] != float64(1) || p.body["targets"] != float64(1) ||
		len(p.body["uses"].([]any)) != 0 {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
	if r := e.remove(t, a.grc, "/v1/frameworks/"+id, "Retired Uses"); r.status != http.StatusNoContent {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	for _, table := range []string{"fw_to_scf_overlay_edges", "scf_overlay_remap_proposals", "scf_overlay_remap_decisions", "framework_posture_targets"} {
		if n := e.count(t, a.id, table); n != 0 {
			t.Errorf("%s keeps %d row(s)", table, n)
		}
	}
	if got := e.scalar(t, `SELECT string_agg(action, ',') FROM fw_to_scf_overlay_edge_audit_log WHERE tenant_id = $1 AND overlay_edge_id = $2`,
		a.id, edge); got != "cascade_removed" {
		t.Fatalf("mapping audit = %q", got)
	}
}

// A control saved while the framework is being removed: whichever holds the
// framework's row first wins, and the other is refused.
func TestFrameworkManage_ControlSavedAtTheSameMoment(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	ctx := context.Background()

	t.Run("the control first", func(t *testing.T) {
		id, _ := e.own(t, a.grc, "Race One", "1")
		// Previewed first, so what waits below is the DELETE.
		digest := e.preview(t, a.grc, "/v1/frameworks/"+id).body["digest"].(string)
		tx := e.appTx(t, a.id)
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, insertControl, uuid.New(), a.id, "Racer", uuid.NewString(), "org-race-one"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.exec(t, `DELETE FROM controls WHERE tenant_id = $1`, a.id) })
		done := make(chan response, 1)
		go func() { done <- e.removeShown(t, a.grc, "/v1/frameworks/"+id, "Race One", digest) }()
		select {
		case r := <-done:
			t.Fatalf("removal did not wait for the open control write: %d %s", r.status, r.raw)
		case <-time.After(time.Second):
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if r := <-done; r.status != http.StatusConflict || !strings.Contains(r.raw, "Racer") {
			t.Fatalf("removal after the control committed: %d %s", r.status, r.raw)
		}
	})

	t.Run("the removal first", func(t *testing.T) {
		id, _ := e.own(t, a.grc, "Race Two", "1")
		removal, err := e.migrate.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = removal.Rollback(ctx) }()
		if _, err := removal.Exec(ctx, `DELETE FROM frameworks WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		write := e.appTx(t, a.id)
		defer func() { _ = write.Rollback(ctx) }()
		done := make(chan error, 1)
		go func() {
			_, err := write.Exec(ctx, insertControl, uuid.New(), a.id, "Late", uuid.NewString(), "org-race-two")
			done <- err
		}()
		select {
		case err := <-done:
			t.Fatalf("control write did not wait for the open removal: %v", err)
		case <-time.After(time.Second):
		}
		if err := removal.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		// The control upload and import answer 409 with this message.
		refusal := <-done
		if msg, ok := control.FrameworkChanged(fmt.Errorf("persist: %w", refusal)); !ok || !strings.Contains(msg, "try again") {
			t.Fatalf("control write after the removal: %v", refusal)
		}
	})
}

func TestFrameworkManage_AuditFailureUndoesTheChange(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	id, _ := e.own(t, a.grc, "Keep Me", "1")
	fn := "fail_" + strings.ReplaceAll(a.id, "-", "")
	e.exec(t, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no audit'; END $$`)
	e.exec(t, `CREATE TRIGGER `+fn+` BEFORE INSERT ON framework_import_audit_log FOR EACH ROW
		WHEN (NEW.tenant_id = '`+a.id+`') EXECUTE FUNCTION `+fn+`()`)
	t.Cleanup(func() {
		e.exec(t, `DROP TRIGGER `+fn+` ON framework_import_audit_log`)
		e.exec(t, `DROP FUNCTION `+fn+`()`)
	})
	if r := e.rename(t, a.grc, id, "Changed"); r.status != http.StatusInternalServerError {
		t.Fatalf("rename: %d %s", r.status, r.raw)
	}
	if r := e.remove(t, a.grc, "/v1/frameworks/"+id, "Keep Me"); r.status != http.StatusInternalServerError {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	if got := e.scalar(t, `SELECT name FROM frameworks WHERE id = $1`, id); got != "Keep Me" {
		t.Fatalf("name = %q", got)
	}
	if n := e.count(t, a.id, "framework_requirements"); n != 2 {
		t.Fatalf("requirements = %d, want 2", n)
	}
}

// A removal is refused once what the preview listed has changed.
func TestFrameworkManage_RemovalRefusedWhenTheListChanged(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	id, ver := e.own(t, a.grc, "Moving", "1")
	whole := e.preview(t, a.grc, "/v1/frameworks/"+id)
	if r := e.removeShown(t, a.grc, "/v1/frameworks/"+id, "Moving", ""); r.status != http.StatusConflict {
		t.Fatalf("remove with no digest: %d %s", r.status, r.raw)
	}
	e.own(t, a.admin, "Moving", "2")
	r := e.removeShown(t, a.grc, "/v1/frameworks/"+id, "Moving", whole.body["digest"].(string))
	if r.status != http.StatusConflict || !strings.Contains(r.raw, "changed since you looked") {
		t.Fatalf("remove after a new version: %d %s", r.status, r.raw)
	}

	// One version: a later upload changes what becomes current.
	path := "/v1/frameworks/versions/" + ver
	one := e.preview(t, a.grc, path)
	e.own(t, a.admin, "Moving", "3")
	if r := e.removeShown(t, a.grc, path, "1", one.body["digest"].(string)); r.status != http.StatusNoContent {
		t.Fatalf("an older version's removal is unaffected by a newer one: %d %s", r.status, r.raw)
	}
	current := e.scalar(t, `SELECT id::text FROM framework_versions WHERE framework_id = $1 AND version = '3'`, id)
	path = "/v1/frameworks/versions/" + current
	one = e.preview(t, a.grc, path)
	e.own(t, a.admin, "Moving", "4")
	if r := e.removeShown(t, a.grc, path, "3", one.body["digest"].(string)); r.status != http.StatusConflict {
		t.Fatalf("remove a version that is no longer current: %d %s", r.status, r.raw)
	}
	if n := e.count(t, a.id, "framework_versions"); n != 3 {
		t.Fatalf("versions = %d, want 3", n)
	}
}

// A retired mapping or a posture target added after the preview goes with the
// removal too, so it is refused until the caller has seen it (#3435).
func TestFrameworkManage_RemovalRefusedWhenWhatGoesWithItChanged(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	_, _, bundledVer := e.bundled(t)
	anchor := uuid.New()
	e.exec(t, `INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title) VALUES ($1, $2, 'X-4', 'x', 'x')`, anchor, bundledVer)
	id, ver := e.own(t, a.grc, "Grows", "1")
	path := "/v1/frameworks/" + id

	for _, change := range []struct {
		name, sql string
		args      []any
	}{
		{"a retired mapping", `INSERT INTO fw_to_scf_overlay_edges (id, tenant_id, framework_requirement_id, scf_anchor_id, relationship_type, strength, rationale, source_ref, created_by, status, retirement_reason, retired_by, retired_at)
			SELECT $4, $1, id, $3, 'equal', 1, 'r', 's', 'test', 'retired', 'wrong', 'test', now()
			  FROM framework_requirements WHERE framework_version_id = $2 AND code = 'A.1'`,
			[]any{a.id, ver, anchor, uuid.New()}},
		{"a posture target", `INSERT INTO framework_posture_targets (tenant_id, framework_version_id, target_value, warning_threshold, critical_threshold, direction, updated_by)
			VALUES ($1, $2, 90, 80, 70, 'higher_is_better', 'test')`,
			[]any{a.id, ver}},
	} {
		shown := e.preview(t, a.grc, path).body["digest"].(string)
		e.exec(t, change.sql, change.args...)
		r := e.removeShown(t, a.grc, path, "Grows", shown)
		if r.status != http.StatusConflict || !strings.Contains(r.raw, "changed since you looked") {
			t.Fatalf("remove after %s was added: %d %s", change.name, r.status, r.raw)
		}
	}
	if r := e.remove(t, a.grc, path, "Grows"); r.status != http.StatusNoContent {
		t.Fatalf("remove once shown: %d %s", r.status, r.raw)
	}
}

// The preview is stale once the framework it would land on gains a version.
func TestFrameworkImport_ConfirmRefusedAfterSomeoneElseAddedAVersion(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	e.own(t, a.grc, "Shared", "1")
	fields := map[string]string{"name": "Shared", "version": "3"}
	p := e.upload(t, previewPath, a.grc, "r.csv", sheet, fields)
	if p.status != http.StatusOK {
		t.Fatalf("preview: %d %s", p.status, p.raw)
	}
	e.own(t, a.admin, "Shared", "2")
	fields["preview_sha256"], _ = p.body["preview_sha256"].(string)
	if r := e.upload(t, confirmPath, a.grc, "r.csv", sheet, fields); r.status != http.StatusConflict {
		t.Fatalf("confirm after a newer version: %d %s", r.status, r.raw)
	}
	if n := e.count(t, a.id, "framework_versions"); n != 2 {
		t.Fatalf("versions = %d, want 2", n)
	}
}
