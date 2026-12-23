//go:build integration

// Issue #3254: the upload response says what a superseding upload left on the
// old control and where to carry it forward, and omits it otherwise.

package controls_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestUploadResponse_LinksLeftBehind(t *testing.T) {
	s := setupHTTP(t)
	type links struct {
		Owners           int64  `json:"owners"`
		Risks            int64  `json:"risks"`
		Exceptions       int64  `json:"exceptions"`
		CarryForwardPath string `json:"carry_forward_path"`
	}
	type resp struct {
		ControlID    string `json:"control_id"`
		SupersededID string `json:"superseded_id"`
		Left         *links `json:"links_left_behind"`
	}
	upload := func(manifest string) resp {
		t.Helper()
		code, raw := postGateTarball(t, s, gateTarball(t, withSCFRelease(manifest, s.scfRelease), nil))
		if code != http.StatusCreated && code != http.StatusOK {
			t.Fatalf("upload: %d %s", code, raw)
		}
		var out resp
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode: %v body=%s", err, raw)
		}
		return out
	}

	v1 := upload(gateJSONPathManifest)
	if v1.Left != nil {
		t.Fatalf("initial upload reported %+v", v1.Left)
	}
	if _, err := s.admin.Exec(context.Background(),
		`INSERT INTO control_owner_assignments (tenant_id, control_id, owner_user_id, assigned_by) VALUES ($1, $2, $3, $3)`,
		s.tenant, v1.ControlID, s.ownerUser); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.admin.Exec(context.Background(), `DELETE FROM control_owner_assignments WHERE tenant_id = $1`, s.tenant)
	})

	v2 := upload(strings.Replace(gateJSONPathManifest, "title: ", "title: Renamed ", 1))
	want := links{Owners: 1, CarryForwardPath: "/v1/controls/" + v1.ControlID + "/carry-forward"}
	if v2.SupersededID != v1.ControlID || v2.Left == nil || *v2.Left != want {
		t.Fatalf("superseding upload = %+v (links %+v), want %+v", v2, v2.Left, want)
	}
}
