//go:build integration

// #3216: a control with the organisation's own ID is named by it. Pins the
// one rule (SQL control_own_id) and that the list, its sort and ?ref=
// search, and both control exports carry it. Covers an own ID with an SCF
// anchor, an own ID with no anchor, and no own ID.

package controls_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	controlsapi "github.com/mgoodric/security-atlas/internal/api/controls"
	"github.com/mgoodric/security-atlas/internal/control"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

func TestControlOwnIDRule(t *testing.T) {
	t.Parallel()
	app := dbtest.NewAppPool(t)
	for name, tc := range map[string]struct{ refs, want string }{
		"organisation reference": {`[{"system":"organisation","kind":"reference","id":"ACME-01"}]`, "ACME-01"},
		"first of several wins":  {`[{"system":"soc2","kind":"tested_under","id":"CC1.1"},{"system":"organisation","kind":"reference","id":"ZZ-9"},{"system":"organisation","kind":"reference","id":"AA-1"}]`, "ZZ-9"},
		"auditor reference only": {`[{"system":"acme-audit","kind":"reference","id":"RA-03"}]`, ""},
		"tested_under only":      {`[{"system":"organisation","kind":"tested_under","id":"CC1.1"}]`, ""},
		"no references":          {`[]`, ""},
	} {
		var got string
		if err := app.QueryRow(context.Background(), `SELECT control_own_id($1::jsonb)`, tc.refs).Scan(&got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s: control_own_id = %q; want %q", name, got, tc.want)
		}
	}
}

func TestControlOwnID_ListSortSearchAndExports(t *testing.T) {
	t.Parallel()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := context.Background()

	tenant := dbtest.SeedTenant(t, admin, "controls")
	anchor := insertAnchor(t, admin, "IAC-37", "Identity & Access Mgmt")
	seed := func(bundle string, scfID *string, refs string) string {
		t.Helper()
		id := insertControl(t, admin, tenant, anchor, "title "+bundle, "IAC", bundle)
		if _, err := admin.Exec(ctx, `UPDATE controls SET scf_id = $2, external_refs = $3::jsonb WHERE id = $1`, id, scfID, refs); err != nil {
			t.Fatalf("seed %s: %v", bundle, err)
		}
		return id.String()
	}
	code := func(s string) *string { return &s }
	anchored := seed("own-anchored", code("IAC-37"), `[{"system":"organisation","kind":"reference","id":"zz-90"}]`)
	unanchored := seed("own-unanchored", nil, `[{"system":"organisation","kind":"reference","id":"ACME-01"}]`)
	if _, err := admin.Exec(ctx, `UPDATE controls SET scf_anchor_id = NULL, anchor_fit = 'none', anchor_fit_note = 'no fit' WHERE id = $1`, unanchored); err != nil {
		t.Fatalf("unanchor: %v", err)
	}
	plain := seed("no-own", code("MON-04"), `[{"system":"acme-audit","kind":"reference","id":"AAA-0"}]`)

	want := map[string]string{anchored: "zz-90", unanchored: "ACME-01", plain: ""}

	var listed struct {
		Controls []struct {
			ID           string `json:"id"`
			SCFID        string `json:"scf_id"`
			OrgControlID string `json:"org_control_id"`
		} `json:"controls"`
	}
	if err := json.Unmarshal(callList(t, app, tenant).Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(listed.Controls) != len(want) {
		t.Fatalf("list: %d rows; want %d", len(listed.Controls), len(want))
	}
	for _, c := range listed.Controls {
		if c.OrgControlID != want[c.ID] {
			t.Errorf("list %s: org_control_id = %q; want %q", c.ID, c.OrgControlID, want[c.ID])
		}
	}

	// Sorted by the ID shown: ACME-01, MON-04 (no own ID), zz-90.
	order := func(query string) []string {
		var out []string
		for _, c := range callListWithState(t, app, tenant, query).Controls {
			out = append(out, c.ID)
		}
		return out
	}
	asc := []string{unanchored, plain, anchored}
	if got := order("include=state&sort=scf_id"); !slices.Equal(got, asc) {
		t.Errorf("sort=scf_id: %v; want %v", got, asc)
	}
	desc := []string{anchored, plain, unanchored}
	if got := order("include=state&sort=-scf_id"); !slices.Equal(got, desc) {
		t.Errorf("sort=-scf_id: %v; want %v", got, desc)
	}
	if got := order("include=state&ref=acme-01"); !slices.Equal(got, []string{unanchored}) {
		t.Errorf("ref=acme-01: %v; want %v", got, []string{unanchored})
	}

	tenantID := uuid.MustParse(tenant)
	for path, router := range map[string]http.Handler{
		"/v1/controls/export?format=csv":         newControlsExportRouter(t, tenantID, true, []string{"control-owner"}),
		"/v1/controls/history/export?format=csv": newControlsHistoryExportRouter(t, tenantID, true, []string{"control-owner"}),
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d body=%s", path, rec.Code, rec.Body.String())
		}
		rows := mustParseControlsCSV(t, rec.Body.String())
		col := slices.Index(rows[0], "org_control_id")
		if col < 0 || len(rows) != len(want)+1 {
			t.Fatalf("%s: header %v, %d rows", path, rows[0], len(rows))
		}
		for _, row := range rows[1:] {
			if row[col] != want[row[0]] {
				t.Errorf("%s %s: org_control_id = %q; want %q", path, row[0], row[col], want[row[0]])
			}
		}
	}

	// JSON and XLSX carry the values too, not only the column.
	for _, format := range []string{"json", "xlsx"} {
		for path, router := range map[string]http.Handler{
			"/v1/controls/export":         newControlsExportRouter(t, tenantID, true, []string{"control-owner"}),
			"/v1/controls/history/export": newControlsHistoryExportRouter(t, tenantID, true, []string{"control-owner"}),
		} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?format="+format, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: status %d", path, format, rec.Code)
			}
			body := extractControlsSearchableText(t, format, rec.Body.Bytes())
			for _, own := range []string{"zz-90", "ACME-01"} {
				if !strings.Contains(body, own) {
					t.Errorf("%s %s: %q missing", path, format, own)
				}
			}
		}
	}

	// The column name is tenant-wide: a page holding only the control with
	// no own ID still reports that the tenant has own IDs.
	page := callListWithState(t, app, tenant, "include=state&sort=scf_id&limit=1&offset=1")
	if len(page.Controls) != 1 || page.Controls[0].ID != plain || !page.HasOrgControlIDs {
		t.Errorf("middle page: rows %v, has_org_control_ids %v", page.Controls, page.HasOrgControlIDs)
	}

	// Two controls sharing one own ID are both listed and both found.
	twin := seed("own-twin", code("IAC-37"), `[{"system":"organisation","kind":"reference","id":"ACME-01"}]`)
	got := order("include=state&ref=ACME-01")
	slices.Sort(got)
	both := []string{unanchored, twin}
	slices.Sort(both)
	if !slices.Equal(got, both) {
		t.Errorf("ref=ACME-01 with two holders: %v; want %v", got, both)
	}
}

// #3344: the names read covers superseded versions, which the list leaves
// out, omits controls with no own ID, and stays inside the tenant.
func TestControlNames_IncludesSupersededVersions(t *testing.T) {
	t.Parallel()
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	ctx := context.Background()
	tenant := dbtest.SeedTenant(t, admin, "controls")
	other := dbtest.SeedTenant(t, admin, "controls")
	anchor := insertAnchor(t, admin, "IAC-38", "Identity & Access Mgmt")
	current := insertControl(t, admin, tenant, anchor, "current", "IAC", "names-current")
	old := insertControl(t, admin, tenant, anchor, "old", "IAC", "names-old")
	foreign := insertControl(t, admin, other, anchor, "foreign", "IAC", "names-foreign")
	if _, err := admin.Exec(ctx, `UPDATE controls SET superseded_by = $2, external_refs = $3::jsonb WHERE id = $1`,
		old, current, `[{"system":"organisation","kind":"reference","id":"ACME-OLD"}]`); err != nil {
		t.Fatalf("supersede: %v", err)
	}
	if _, err := admin.Exec(ctx, `UPDATE controls SET external_refs = $2::jsonb WHERE id = $1`,
		foreign, `[{"system":"organisation","kind":"reference","id":"ACME-FOREIGN"}]`); err != nil {
		t.Fatalf("foreign own id: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/controls/names", nil)
	controlsapi.NewNamesHandler(control.NewStore(app)).List(rec, req.WithContext(dbtest.WithTenantCtx(t, tenant)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Controls []struct {
			ID           string `json:"id"`
			OrgControlID string `json:"org_control_id"`
		} `json:"controls"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string]string{}
	for _, c := range body.Controls {
		got[c.ID] = c.OrgControlID
	}
	if _, listed := got[current.String()]; listed || len(got) != 1 || got[old.String()] != "ACME-OLD" {
		t.Errorf("names = %v", got)
	}
	if _, leaked := got[foreign.String()]; leaked {
		t.Error("another tenant's control is named")
	}
}
