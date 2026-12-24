package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/controlimport"
)

// decideAPI stands in for the rows list and the approve / reject routes of
// one batch, recording the decision request it received.
type decideAPI struct {
	status   int
	response any
	gotPath  string
	gotAuth  string
	gotBody  map[string]any
}

func (a *decideAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/controls/imports/batch-1/rows" {
			_ = json.NewEncoder(w).Encode(controlimport.RowList{BatchID: "batch-1", Rows: []controlimport.BatchControl{
				{ID: "row-uuid-2", RowNumber: 2, ExternalID: "ORG-AC-01"},
				{ID: "row-uuid-3", RowNumber: 3, ExternalID: "ORG-AC-02"},
			}})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "unexpected "+r.Method, http.StatusMethodNotAllowed)
			return
		}
		a.gotPath, a.gotAuth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &a.gotBody)
		w.WriteHeader(a.status)
		_ = json.NewEncoder(w).Encode(a.response)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestControlsImportReject_SurfacesRefusal(t *testing.T) {
	resetControlsAuth(t)
	api := &decideAPI{status: http.StatusForbidden, response: map[string]string{
		"error": "a person must approve or reject: sign in as a user",
	}}
	srv := api.server(t)

	_, err := runImportCmd(t, "--endpoint", srv.URL, "--token", "machine",
		"controls", "import", "reject", "batch-1", "row-uuid-2", "--reason", "no")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "a person must approve") {
		t.Fatalf("err = %v, want the API's 403", err)
	}
}

func TestControlsImportReject_UnknownRowNumber(t *testing.T) {
	resetControlsAuth(t)
	api := &decideAPI{status: http.StatusOK}
	srv := api.server(t)

	_, err := runImportCmd(t, "--endpoint", srv.URL, "--token", "tok",
		"controls", "import", "reject", "batch-1", "9", "--reason", "no")
	if err == nil || !strings.Contains(err.Error(), "no staged row 9") {
		t.Fatalf("err = %v", err)
	}
	if api.gotPath != "" {
		t.Errorf("reject was sent to %q", api.gotPath)
	}
}

func TestControlsImportReject(t *testing.T) {
	resetControlsAuth(t)
	api := &decideAPI{status: http.StatusOK, response: controlimport.RowDecision{
		RowNumber: 3, ExternalID: "ORG-AC-02", Status: controlimport.RowStatusRejected,
		DecidedBy: "user-1", RejectionReason: "covered by ORG-AC-01",
	}}
	srv := api.server(t)

	out, err := runImportCmd(t, "--endpoint", srv.URL, "--token", "tok",
		"controls", "import", "reject", "batch-1", "3", "--reason", "covered by ORG-AC-01")
	if err != nil {
		t.Fatalf("reject: %v\n%s", err, out)
	}
	if api.gotPath != "/v1/controls/imports/batch-1/rows/row-uuid-3/reject" || api.gotBody["reason"] != "covered by ORG-AC-01" {
		t.Errorf("path=%q body=%v", api.gotPath, api.gotBody)
	}
	for _, want := range []string{"row 3  ORG-AC-02  rejected", "reason:  covered by ORG-AC-01", "decided by user-1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestControlsImportReject_RequiresReason(t *testing.T) {
	resetControlsAuth(t)
	_, err := runImportCmd(t, "--endpoint", "http://127.0.0.1:1", "--token", "tok",
		"controls", "import", "reject", "batch-1", "3")
	if err == nil || !strings.Contains(err.Error(), "--reason is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestControlsImportShow_PrintsDecisions(t *testing.T) {
	resetControlsAuth(t)
	var path, query, auth string
	srv := rowsAPI(t, http.StatusOK, controlimport.RowList{
		BatchID: "batch-1",
		Rows: []controlimport.BatchControl{
			{ID: "r2", RowNumber: 2, ExternalID: "ORG-AC-01", Title: "MFA", Status: "approved", ControlID: "ctl-1", ApprovedSCFID: "IAC-06"},
			{ID: "r3", RowNumber: 3, ExternalID: "ORG-AC-02", Title: "Review", Status: "rejected", RejectionReason: "out of scope"},
			{ID: "r7", RowNumber: 7, ExternalID: "ORG-HR-01", Title: "Checks", Status: "duplicate", ControlID: "ctl-9"},
		},
	}, &path, &query, &auth)

	out, err := runImportCmd(t, "--endpoint", srv.URL, "--token", "tok", "controls", "import", "show", "batch-1")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, out)
	}
	for _, want := range []string{
		"  id: r2\n  approved as control ctl-1 (IAC-06)\n",
		"  id: r3\n  rejected: out of scope\n",
		"  id: r7\n  duplicate of control ctl-9\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
