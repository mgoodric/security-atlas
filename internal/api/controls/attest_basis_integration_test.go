//go:build integration

// #3256: a manual attestation records what admitted the attestor, names no
// role they lack in its scope, and says when they assigned themselves.

package controls_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/dbtest"
)

type recordedBasis struct {
	recordID     string
	authorizedBy string
	selfAssigned bool
	scope        string
}

// attestAndRead attests with body and reads back what the ledger recorded.
func attestAndRead(t *testing.T, s setupResult, bearer, controlID string, body map[string]any) recordedBasis {
	t.Helper()
	status, raw := httpJSON(t, s, http.MethodPost, "/v1/controls/"+controlID+"/attestations", bearer, body)
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("attest: %d %s", status, raw)
	}
	var resp struct {
		RecordID string `json:"record_id"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode attest: %v", err)
	}
	out := recordedBasis{recordID: resp.RecordID}
	if err := dbtest.NewMigratePool(t).QueryRow(t.Context(), `
		SELECT COALESCE(payload->>'authorized_by', ''),
		       COALESCE((payload->>'self_assigned_owner')::boolean, false),
		       scope_canonical::text
		  FROM evidence_records WHERE id = $1`, resp.RecordID).
		Scan(&out.authorizedBy, &out.selfAssigned, &out.scope); err != nil {
		t.Fatalf("read ledger row: %v", err)
	}
	return out
}

func basisBody(statement string) map[string]any {
	return map[string]any{"statement": statement, "attestation_data": map[string]any{"reviewer": "r@example.invalid"}}
}

func TestAttest3256_RecordsWhatAdmittedTheAttestor(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	_, admin := s.session("admin")
	ownerID, owner := s.session("control_owner")
	selfID, self := s.session("grc_engineer")
	controlID := activeControl(t, s, "basis_3256_assigned")

	// Assigned by someone else.
	assignOwner(t, s, admin, controlID, ownerID)
	got := attestAndRead(t, s, owner, controlID, basisBody("Assigned."))
	if got.authorizedBy != "assigned_owner" || got.selfAssigned {
		t.Fatalf("assigned owner: %+v", got)
	}
	if strings.Contains(got.scope, bundleRole) || !strings.Contains(got.scope, "assigned_owner") {
		t.Fatalf("assigned owner scope names the role: %s", got.scope)
	}

	// Assigned by the attestor: recorded, not refused.
	assignOwner(t, s, self, controlID, selfID)
	got = attestAndRead(t, s, self, controlID, basisBody("Self."))
	if got.authorizedBy != "assigned_owner" || !got.selfAssigned {
		t.Fatalf("self-assigned owner: %+v", got)
	}

	// A retry after the basis changed still answers with the first record:
	// assigned by the admin, then, before the retry, by the attestor.
	assignOwner(t, s, admin, controlID, ownerID)
	assignOwner(t, s, admin, controlID, selfID)
	retry := basisBody("Retried.")
	first := attestAndRead(t, s, self, controlID, retry)
	if first.selfAssigned {
		t.Fatalf("assigned by the admin: %+v", first)
	}
	assignOwner(t, s, admin, controlID, ownerID)
	assignOwner(t, s, self, controlID, selfID)
	if again := attestAndRead(t, s, self, controlID, retry); again.recordID != first.recordID {
		t.Fatalf("retry wrote a second record: %s != %s", again.recordID, first.recordID)
	}

	// The admin flag on a caller who neither holds the role nor owns it.
	got = attestAndRead(t, s, s.adminBear, controlID, basisBody("Admin flag."))
	if got.authorizedBy != "admin" || got.selfAssigned || strings.Contains(got.scope, bundleRole) {
		t.Fatalf("admin flag: %+v", got)
	}
}

func TestAttest3256_OwnerRoleKeepsTheRoleInScope(t *testing.T) {
	s := setupHTTP(t)
	cleanupOwnerRows(t, s)
	_, admin := s.session("admin")
	holderID, holder := s.session("grc_engineer")
	controlID := uploadBundle(t, s, "basis_3256_role")

	got := attestAndRead(t, s, s.ownerBear, controlID, basisBody("By role."))
	if got.authorizedBy != "owner_role" || got.selfAssigned || !strings.Contains(got.scope, `["`+ownerRole+`"]`) {
		t.Fatalf("owner role: %+v", got)
	}

	// An assigned owner who does not hold the role is not labelled with it.
	assignOwner(t, s, admin, controlID, holderID)
	got = attestAndRead(t, s, holder, controlID, basisBody("By assignment."))
	if got.authorizedBy != "assigned_owner" || strings.Contains(got.scope, `["`+ownerRole+`"]`) {
		t.Fatalf("assigned, no role: %+v", got)
	}
}
