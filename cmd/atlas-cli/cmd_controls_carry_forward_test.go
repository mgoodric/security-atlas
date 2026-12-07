package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControlsCarryForward_PostsAndPrintsCounts(t *testing.T) {
	var gotMethod, gotURI, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotURI, gotAuth = r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"old_control_id":"11111111-1111-1111-1111-111111111111",` +
			`"new_control_id":"22222222-2222-2222-2222-222222222222","dry_run":true,` +
			`"tables":[{"table":"exceptions","moved":2,"left_behind":0},` +
			`{"table":"control_owner_assignments","moved":0,"left_behind":1}]}`))
	}))
	defer srv.Close()
	saved := common
	t.Cleanup(func() { common = saved })
	common.endpoint, common.token = srv.URL, "tok"

	cmd := newControlsCarryForwardCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.ParseFlags([]string{"--dry-run"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	if err := cmd.RunE(cmd, []string{"11111111-1111-1111-1111-111111111111"}); err != nil {
		t.Fatalf("RunE: %v", err)
	}
	if gotMethod != http.MethodPost || gotURI != "/v1/controls/11111111-1111-1111-1111-111111111111/carry-forward?dry_run=true" {
		t.Fatalf("request = %s %s", gotMethod, gotURI)
	}
	if gotAuth != "Bearer tok" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	for _, want := range []string{"dry run: nothing was changed", "would move 2", "left on the old control 1", "would move 2 row(s)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestControlsCarryForward_ErrorSurfaces409(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"control has no successor: it is the active version of its bundle"}`))
	}))
	defer srv.Close()
	saved := common
	t.Cleanup(func() { common = saved })
	common.endpoint, common.token = srv.URL, "tok"

	cmd := newControlsCarryForwardCmd()
	err := cmd.RunE(cmd, []string{"11111111-1111-1111-1111-111111111111"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 409") || !strings.Contains(err.Error(), "no successor") {
		t.Fatalf("err = %v, want HTTP 409 naming the missing successor", err)
	}
}
