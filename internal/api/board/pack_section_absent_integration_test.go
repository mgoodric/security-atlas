//go:build integration

package board_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/board"
	"github.com/mgoodric/security-atlas/internal/dbtest"
)

// storedState is everything a write to a pack would move.
func storedState(t *testing.T, admin *pgxpool.Pool, tenant, packID string) string {
	t.Helper()
	var state string
	if err := admin.QueryRow(context.Background(), `
		SELECT concat_ws('|', content::text, narrative_md, status, updated_at::text,
			(SELECT count(*) FROM decision_audit_log WHERE tenant_id = $1 AND action = 'approval_reset')::text)
		FROM board_packs WHERE tenant_id = $1 AND id = $2`, tenant, packID).Scan(&state); err != nil {
		t.Fatalf("stored state: %v", err)
	}
	return state
}

// A draft stored without one section takes no write, and says what to do.
func TestPackDraftWithoutASection_AsksForANewPack(t *testing.T) {
	admin := dbtest.NewMigratePool(t)
	app := dbtest.NewAppPool(t)
	for _, approved := range []bool{false, true} {
		name := "unapproved"
		if approved {
			name = "approved"
		}
		t.Run(name, func(t *testing.T) {
			tenant := freshPackTenant(t, admin)
			env := testServer(t, app, tenant)
			packID := generateDraftPack(t, env, "2026-03-31")
			base := "/v1/board-packs/" + packID

			if approved {
				for _, key := range board.SectionKeys {
					resp, body := doJSON(t, env, http.MethodPost, base+"/sections/"+key+"/approve", approveBody(t, env, packID, key))
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("approve %s = %d (body: %v)", key, resp.StatusCode, body)
					}
				}
			}
			if _, err := admin.Exec(context.Background(),
				`UPDATE board_packs SET content = content #- '{sections,asks}' WHERE id = $1`, packID); err != nil {
				t.Fatalf("remove section: %v", err)
			}
			before := storedState(t, admin, tenant, packID)
			other := board.SectionKeys[0]
			otherHash := approveBody(t, env, packID, other)

			requests := []struct {
				name, method, path string
				body               any
			}{
				{"approve absent, no hash", http.MethodPost, base + "/sections/asks/approve", map[string]any{}},
				{"approve absent, empty hash", http.MethodPost, base + "/sections/asks/approve",
					map[string]any{"content_hash": board.SectionHash(board.Section{})}},
				{"edit absent", http.MethodPut, base + "/sections/asks", map[string]any{"override_text": "Invented text."}},
				{"edit other", http.MethodPut, base + "/sections/" + other, map[string]any{"override_text": "Invented text."}},
				{"publish", http.MethodPost, base + "/publish", map[string]any{"published_by": "Invented Person"}},
			}
			// Approving an approved section again writes nothing and answers 200.
			if !approved {
				requests = append(requests, struct {
					name, method, path string
					body               any
				}{"approve other", http.MethodPost, base + "/sections/" + other + "/approve", otherHash})
			}
			for _, rq := range requests {
				resp, body := doJSON(t, env, rq.method, rq.path, rq.body)
				if resp.StatusCode != http.StatusConflict {
					t.Errorf("%s = %d, want 409 (body: %v)", rq.name, resp.StatusCode, body)
				}
				if msg, _ := body["error"].(string); !strings.Contains(msg, "generate a new pack") {
					t.Errorf("%s error = %q, want it to ask for a new pack", rq.name, msg)
				}
				if storedState(t, admin, tenant, packID) != before {
					t.Fatalf("%s wrote to the pack", rq.name)
				}
			}
		})
	}
}
