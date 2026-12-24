//go:build integration

// #3215 — mapping a control already confirmed as having no fit, a release
// that is no longer current, who wrote each note, the audit rows, and the
// tenant's own framework.

package controlimports_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/dbtest"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

type notedVersions struct {
	Versions []struct {
		AnchorFit     string  `json:"anchor_fit"`
		AnchorFitNote *string `json:"anchor_fit_note"`
		UploadedBy    *string `json:"uploaded_by"`
		NoteBy        *string `json:"note_by"`
	} `json:"versions"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestMapControlConfirmedAsNoFit(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)

	// A release that is no longer current, holding the same code.
	oldRelease := "old-3215-" + uuid.NewString()[:8]
	oldVersion := uuid.New()
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM framework_versions WHERE id = $1`, oldVersion)
	})
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO framework_versions (id, tenant_id, framework_id, version, status)
		SELECT $1, NULL, id, $2, 'legacy' FROM frameworks WHERE slug = 'scf' AND tenant_id IS NULL LIMIT 1`,
		oldVersion, oldRelease); err != nil {
		t.Fatalf("seed old release: %v", err)
	}

	b := stageFixture(t, env.testEnv, cat.framework)
	id := approveNotMapped(t, env.testEnv, b, "ORG-AC-01")
	const why = "no SCF control names this"
	status, raw := doPost(t, env.testEnv, env.bearer, "/v1/controls/"+id+"/no-fit", map[string]any{"note": why})
	if status != http.StatusOK {
		t.Fatalf("no-fit = %d %s", status, raw)
	}
	var none control.SettleResult
	if err := json.Unmarshal(raw, &none); err != nil {
		t.Fatalf("decode: %v", err)
	}
	noneID := none.ControlID.String()

	// The note is there to read before mapping.
	sug := getBody(t, env.testEnv, "/v1/controls/"+noneID+"/anchor-suggestions")
	if !strings.Contains(sug, fmt.Sprintf(`"anchor_fit_note":%q`, why)) {
		t.Errorf("suggestions = %s, want the existing note", sug)
	}

	path := "/v1/controls/" + noneID + "/anchor"
	body := map[string]any{
		"scf_id": cat.anchors["mfa"], "scf_release": oldRelease,
		"anchor_fit": "partial", "anchor_fit_note": "misses the hardware token",
	}
	status, raw = doPost(t, env.testEnv, env.bearer, path, body)
	if status != http.StatusConflict || !strings.Contains(string(raw), "no longer current") {
		t.Fatalf("old release = %d %s, want 409", status, raw)
	}
	body["scf_release"] = cat.scfRelease
	status, raw = doPost(t, env.testEnv, env.bearer, path, body)
	if status != http.StatusOK {
		t.Fatalf("map = %d %s", status, raw)
	}
	var mapped control.SettleResult
	if err := json.Unmarshal(raw, &mapped); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if mapped.AnchorFit != control.AnchorFitPartial || mapped.Version != 3 {
		t.Errorf("mapped = %+v", mapped)
	}

	versionsPath := "/v1/controls/" + mapped.ControlID.String() + "/versions"
	var v notedVersions
	getJSON(t, env.testEnv, versionsPath, &v)
	me := env.user.String()
	if len(v.Versions) != 3 || str(v.Versions[0].AnchorFitNote) != "misses the hardware token" ||
		str(v.Versions[0].NoteBy) != me || v.Versions[1].AnchorFit != control.AnchorFitNone ||
		str(v.Versions[1].AnchorFitNote) != why || str(v.Versions[1].NoteBy) != me || v.Versions[2].NoteBy != nil {
		t.Fatalf("versions = %+v", v.Versions)
	}
	// #3373: ?note_authors=false keeps the notes and skips who wrote them.
	var bare notedVersions
	getJSON(t, env.testEnv, versionsPath+"?note_authors=false", &bare)
	if len(bare.Versions) != 3 || str(bare.Versions[0].AnchorFitNote) != "misses the hardware token" ||
		bare.Versions[0].NoteBy != nil || bare.Versions[1].NoteBy != nil {
		t.Fatalf("versions without note authors = %+v", bare.Versions)
	}

	// One audit row per choice, with the control, fit, anchor and who.
	rows, err := admin.Query(context.Background(), `
		SELECT action, actor, old_control_id::text, new_control_id::text, anchor_fit, COALESCE(scf_id, '')
		FROM control_anchor_choice_audit_log WHERE tenant_id = $1 ORDER BY occurred_at`, tenant)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var f [6]string
		if err := rows.Scan(&f[0], &f[1], &f[2], &f[3], &f[4], &f[5]); err != nil {
			t.Fatalf("scan audit: %v", err)
		}
		got = append(got, strings.Join(f[:], "|"))
	}
	want := []string{
		strings.Join([]string{"no_fit", me, id, noneID, "none", ""}, "|"),
		strings.Join([]string{"mapped", me, noneID, mapped.ControlID.String(), "partial", cat.anchors["mfa"]}, "|"),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// A note reworded in place is credited to whoever reworded it.
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	store := control.NewStore(app)
	_, yamlBytes, err := store.BundleManifest(ctx, mapped.ControlID)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
		t.Fatalf("parse bundle: %v", err)
	}
	doc["anchor_fit_note"] = "reworded by someone else"
	reworded, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	edited, err := control.FinalizeBundleForHTTP(reworded)
	if err != nil {
		t.Fatalf("edit bundle: %v", err)
	}
	if res, err := store.Upload(ctx, edited, "someone-else"); err != nil || !res.UpdatedInPlace {
		t.Fatalf("in-place edit = %+v, %v", res, err)
	}
	getJSON(t, env.testEnv, versionsPath, &v)
	if str(v.Versions[0].NoteBy) != "someone-else" || str(v.Versions[0].UploadedBy) != me {
		t.Errorf("after edit = %+v", v.Versions[0])
	}

	// #3319 — a later version someone else writes with the same note leaves
	// the note credited to its author.
	doc["anchor_fit_note"] = "reworded by someone else"
	doc["title"] = "Retitled by a third person"
	retitled, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	next, err := control.FinalizeBundleForHTTP(retitled)
	if err != nil {
		t.Fatalf("next bundle: %v", err)
	}
	res, err := store.Upload(ctx, next, "a-third-person")
	if err != nil || res.UpdatedInPlace || res.Version != 4 {
		t.Fatalf("superseding upload = %+v, %v", res, err)
	}
	getJSON(t, env.testEnv, "/v1/controls/"+res.ControlID.String()+"/versions", &v)
	if str(v.Versions[0].UploadedBy) != "a-third-person" || str(v.Versions[0].NoteBy) != "someone-else" {
		t.Errorf("carried note = %+v", v.Versions[0])
	}

	// #3319 — a bundle upload may not introduce a note past the cap.
	doc["anchor_fit_note"] = strings.Repeat("x", 2001)
	long, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	tooLong, err := control.FinalizeBundleForHTTP(long)
	if err != nil {
		t.Fatalf("long bundle: %v", err)
	}
	if _, err := store.Upload(ctx, tooLong, me); err == nil || !strings.Contains(err.Error(), "exceeds 2000") {
		t.Errorf("long note upload = %v, want it refused", err)
	}
}

func TestUnmappedControlsReadTheTenantsOwnFramework(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	cat := seedCatalog(t, admin)
	tenant := freshTenant(t, admin)
	env := decisionServer(t, app, tenant)

	// The tenant's own framework under the global one's slug.
	fwID, fwVer, reqID := uuid.New(), uuid.New(), uuid.New()
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DELETE FROM frameworks WHERE id = $1`, fwID)
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, 'Own', $3, 'test')`, []any{fwID, tenant, cat.framework}},
		{`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status) VALUES ($1, $2, $3, '1', 'current')`, []any{fwVer, tenant, fwID}},
		{`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title) VALUES ($1, $2, $3, 'OWN-1', 'Own')`, []any{reqID, tenant, fwVer}},
	} {
		if _, err := admin.Exec(context.Background(), q.sql, q.args...); err != nil {
			t.Fatalf("seed own framework: %v", err)
		}
	}
	ctx, err := tenancy.WithTenant(context.Background(), tenant)
	if err != nil {
		t.Fatalf("tenant context: %v", err)
	}
	bundle, err := control.FinalizeBundleForHTTP([]byte(fmt.Sprintf(`bundle_schema_version: "1"
bundle_id: own-3215
title: "Own framework control"
anchor_fit: not_mapped_yet
implementation_type: manual_attested
external_refs:
  - system: %s
    kind: tested_under
    id: own-1
`, cat.framework)))
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if _, err := control.NewStore(app).Upload(ctx, bundle, env.user.String()); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if raw := getBody(t, env.testEnv, "/v1/controls/unmapped"); !strings.Contains(raw, reqID.String()) {
		t.Errorf("list = %s, want the tenant's requirement %s", raw, reqID)
	}
}
