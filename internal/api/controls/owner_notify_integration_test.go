//go:build integration

// #3231: assigning a control owner tells them, lists the work for them and
// lets them do it. Production router, real OPA, real RLS.

package controls_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// bundleRole is an owner_role no test session holds, so only assignment can
// admit an attestation.
const bundleRole = "security_lead"

type ownedNote struct {
	Type    string `json:"type"`
	Payload struct {
		Link     string `json:"link"`
		Controls []struct {
			ControlID string `json:"control_id"`
			Title     string `json:"title"`
			Action    string `json:"action"`
			Link      string `json:"link"`
		} `json:"controls"`
	} `json:"payload"`
}

func ownerNotes(t *testing.T, s setupResult, bearer string) []ownedNote {
	t.Helper()
	status, raw := httpJSON(t, s, http.MethodGet, "/v1/me/notifications", bearer, nil)
	if status != http.StatusOK {
		t.Fatalf("notifications: %d %s", status, raw)
	}
	var body struct {
		Notifications []ownedNote `json:"notifications"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode notifications: %v", err)
	}
	var out []ownedNote
	for _, n := range body.Notifications {
		if n.Type == "control.owner_assigned" {
			out = append(out, n)
		}
	}
	return out
}

// controlItemsFor returns the control rows of the caller's list, by id.
func controlItemsFor(t *testing.T, s setupResult, bearer, query string) map[string]string {
	t.Helper()
	status, raw := httpJSON(t, s, http.MethodGet, "/v1/needs-attention?type=control&limit=100&"+query, bearer, nil)
	if status != http.StatusOK {
		t.Fatalf("needs-attention: %d %s", status, raw)
	}
	var body struct {
		Items []struct {
			ID   string `json:"id"`
			Link string `json:"link"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode needs-attention: %v", err)
	}
	out := map[string]string{}
	for _, it := range body.Items {
		if _, dup := out[it.ID]; dup {
			t.Fatalf("control listed twice: %s", raw)
		}
		out[it.ID] = it.Link
	}
	return out
}

func assignOwner(t *testing.T, s setupResult, bearer, controlID string, owner uuid.UUID) {
	t.Helper()
	status, raw := httpJSON(t, s, http.MethodPost, "/v1/controls/"+controlID+"/owner", bearer,
		map[string]any{"owner_user_id": owner.String()})
	if status != http.StatusOK {
		t.Fatalf("assign: %d %s", status, raw)
	}
}

func canAttest(t *testing.T, s setupResult, bearer, controlID string) bool {
	t.Helper()
	status, raw := httpJSON(t, s, http.MethodGet, "/v1/controls/"+controlID+"/attest-form", bearer, nil)
	if status != http.StatusOK {
		t.Fatalf("attest-form: %d %s", status, raw)
	}
	var body struct {
		Can bool `json:"caller_can_attest"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode attest-form: %v", err)
	}
	return body.Can
}

func attestStatus(t *testing.T, s setupResult, bearer, controlID string) int {
	t.Helper()
	status, _ := httpJSON(t, s, http.MethodPost, "/v1/controls/"+controlID+"/attestations", bearer,
		map[string]any{"statement": "It operates.", "attestation_data": map[string]any{"reviewer": "r@example.invalid"}})
	return status
}

// activeControl uploads a manual bundle and activates it: uploads land as
// draft, and needs-attention lists active controls.
func activeControl(t *testing.T, s setupResult, bundleID string) string {
	t.Helper()
	id := uploadBundleOwnedBy(t, s, bundleID, bundleRole)
	if _, err := s.admin.Exec(t.Context(), "UPDATE controls SET lifecycle_state = 'active' WHERE id = $1", id); err != nil {
		t.Fatalf("activate: %v", err)
	}
	return id
}

func cleanupOwnerRows(t *testing.T, s setupResult) {
	t.Helper()
	t.Cleanup(func() {
		for _, table := range []string{"notifications", "user_notification_preferences", "control_owner_assignment_audit_log", "control_owner_assignments"} {
			_, _ = s.admin.Exec(context.Background(), "DELETE FROM "+table+" WHERE tenant_id = $1", s.tenant)
		}
	})
}

func TestOwnerAssigned_IsToldSeesItAttestsAndItLeaves(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	_, admin := s.session("admin")
	ownerID, owner := s.session("control_owner")
	otherID, other := s.session("control_owner")
	controlID := activeControl(t, s, "owner_3231_one")

	if canAttest(t, s, owner, controlID) {
		t.Fatal("can attest before being assigned")
	}
	assignOwner(t, s, admin, controlID, ownerID)
	assignOwner(t, s, admin, controlID, ownerID) // unchanged: no second note

	notes := ownerNotes(t, s, owner)
	link := "/controls/" + controlID + "/attest"
	if len(notes) != 1 || notes[0].Payload.Link != link || len(notes[0].Payload.Controls) != 1 ||
		notes[0].Payload.Controls[0].Action != "Attest" {
		t.Fatalf("notifications = %+v", notes)
	}
	if got := len(ownerNotes(t, s, other)); got != 0 {
		t.Fatalf("a bystander got %d notifications", got)
	}
	if got := controlItemsFor(t, s, owner, "for=me"); got[controlID] != link {
		t.Fatalf("for=me = %v; want %s at once", got, controlID)
	}
	if _, listed := controlItemsFor(t, s, other, "for=me")[controlID]; listed {
		t.Fatal("listed for someone who does not own it")
	}

	// Owner filter: admins and GRC leads only.
	if got := controlItemsFor(t, s, admin, "owner="+ownerID.String()); len(got) != 1 {
		t.Fatalf("owner filter = %v", got)
	}
	if got := controlItemsFor(t, s, admin, "owner="+otherID.String()); len(got) != 0 {
		t.Fatalf("other owner filter = %v", got)
	}
	if status, _ := httpJSON(t, s, http.MethodGet, "/v1/needs-attention?owner="+ownerID.String(), owner, nil); status != http.StatusForbidden {
		t.Fatalf("control_owner owner filter: %d", status)
	}

	if canAttest(t, s, other, controlID) || attestStatus(t, s, other, controlID) != http.StatusForbidden {
		t.Fatal("an unassigned control_owner can attest")
	}
	if !canAttest(t, s, owner, controlID) {
		t.Fatal("the assigned owner cannot attest")
	}
	if got := attestStatus(t, s, owner, controlID); got != http.StatusCreated {
		t.Fatalf("owner attest: %d", got)
	}
	if _, listed := controlItemsFor(t, s, owner, "for=me")[controlID]; listed {
		t.Fatal("still listed after the attestation")
	}

	// The record alone is history: with no evaluation to show it, the
	// control still does not read as never evidenced.
	if _, err := s.admin.Exec(t.Context(), "DELETE FROM control_evaluations WHERE control_id = $1", controlID); err != nil {
		t.Fatalf("drop evaluations: %v", err)
	}
	if got := controlItemsFor(t, s, owner, "for=me")[controlID]; got == link {
		t.Fatal("an attested control with no evaluation reads as never evidenced")
	}
}

// Assignment grants no role: a viewer named owner still cannot attest.
func TestOwnerAssigned_ViewerCannotAttest(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	_, admin := s.session("admin")
	viewerID, viewer := s.session("viewer")
	controlID := activeControl(t, s, "owner_3231_viewer")
	assignOwner(t, s, admin, controlID, viewerID)
	if canAttest(t, s, viewer, controlID) {
		t.Fatal("caller_can_attest for a viewer")
	}
	if got := attestStatus(t, s, viewer, controlID); got != http.StatusForbidden {
		t.Fatalf("viewer attest: %d", got)
	}
}

func TestOwnerAssigned_BulkSelfAndMute(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	adminID, admin := s.session("admin")
	ownerID, owner := s.session("control_owner")
	ids := []string{
		activeControl(t, s, "owner_3231_b1"),
		activeControl(t, s, "owner_3231_b2"),
		activeControl(t, s, "owner_3231_b3"),
	}

	assignOwner(t, s, admin, ids[0], adminID) // self: nobody is told
	if got := ownerNotes(t, s, admin); len(got) != 0 {
		t.Fatalf("self-assignment notified: %+v", got)
	}

	assignOwner(t, s, admin, ids[1], ownerID)
	status, raw := httpJSON(t, s, http.MethodPost, "/v1/controls:bulk-assign-owner", admin,
		map[string]any{"owner_user_id": ownerID.String(), "control_ids": ids})
	if status != http.StatusOK {
		t.Fatalf("bulk: %d %s", status, raw)
	}
	notes := ownerNotes(t, s, owner)
	if len(notes) != 2 {
		t.Fatalf("want the single and one bulk notification; got %+v", notes)
	}
	var bulk int
	for _, n := range notes {
		if len(n.Payload.Controls) == 2 {
			bulk++
			if n.Payload.Link != "/controls?owner="+ownerID.String() {
				t.Fatalf("bulk link = %q", n.Payload.Link)
			}
			for _, c := range n.Payload.Controls {
				if c.ControlID == ids[1] {
					t.Fatal("the already-owned control is in the bulk notification")
				}
			}
		}
	}
	if bulk != 1 {
		t.Fatalf("notifications = %+v", notes)
	}

	mutedID, muted := s.session("control_owner")
	status, raw = httpJSON(t, s, http.MethodPatch, "/v1/me/preferences", muted,
		map[string]any{"preferences": map[string]any{"control_owner_assigned": map[string]any{"in_app": false}}})
	if status != http.StatusOK {
		t.Fatalf("mute: %d %s", status, raw)
	}
	assignOwner(t, s, admin, ids[0], mutedID)
	if got := ownerNotes(t, s, muted); len(got) != 0 {
		t.Fatalf("muted kind was written: %+v", got)
	}
}

// #3344: the notification names the control by its own ID.
func TestOwnerAssigned_NamesControlByOwnID(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	_, admin := s.session("admin")
	ownerID, owner := s.session("control_owner")
	controlID := activeControl(t, s, "owner_3344_named")
	if _, err := s.admin.Exec(t.Context(), `UPDATE controls SET external_refs = $2::jsonb WHERE id = $1`,
		controlID, `[{"system":"organisation","kind":"reference","id":"ACME-21"}]`); err != nil {
		t.Fatalf("set own ID: %v", err)
	}
	assignOwner(t, s, admin, controlID, ownerID)
	notes := ownerNotes(t, s, owner)
	if len(notes) != 1 || len(notes[0].Payload.Controls) != 1 ||
		!strings.HasPrefix(notes[0].Payload.Controls[0].Title, "ACME-21 — ") {
		t.Fatalf("notifications = %+v", notes)
	}
}
