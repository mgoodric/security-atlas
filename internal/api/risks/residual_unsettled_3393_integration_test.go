//go:build integration

// #3393 — a residual that will not hold still while a request recalculates it
// does not turn a committed link, unlink or PATCH into an error. A trigger
// flips a link's design score after every residual write, so each check after
// a write derives a different score.
//
// Run with:
//
//	go test -tags=integration -count=1 -run TestResidualUnsettled_3393 ./internal/api/risks/

package risks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func keepResidualMoving(t *testing.T, env transitionEnv, riskID string) {
	t.Helper()
	name := "test_3393_" + strings.ReplaceAll(riskID, "-", "")
	id := uuid.MustParse(riskID).String()
	for _, q := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
			BEGIN
				UPDATE risk_control_links SET design_score = CASE WHEN design_score = 0.5 THEN 0.6 ELSE 0.5 END
				WHERE risk_id = NEW.id;
				RETURN NEW;
			END $$`, name),
		fmt.Sprintf(`CREATE TRIGGER %s AFTER UPDATE OF residual_score ON risks
			FOR EACH ROW WHEN (NEW.id = '%s') EXECUTE FUNCTION %s()`, name, id, name),
	} {
		if _, err := env.admin.Exec(context.Background(), q); err != nil {
			t.Fatalf("install trigger: %v", err)
		}
	}
	t.Cleanup(func() {
		if _, err := env.admin.Exec(context.Background(), `DROP FUNCTION `+name+` CASCADE`); err != nil {
			t.Errorf("drop trigger: %v", err)
		}
	})
}

// sameAsGet fails unless the response's risk is the one a following GET reads,
// so its ETag is good for the next If-Match edit.
func sameAsGet(t *testing.T, env transitionEnv, riskID string, body map[string]any) {
	t.Helper()
	code, got := env.do(t, http.MethodGet, "/v1/risks/"+riskID, env.ownerJWT, nil)
	if code != http.StatusOK {
		t.Fatalf("GET: status %d: %v", code, got)
	}
	if p, g := riskField(t, body, "updated_at"), riskField(t, got, "updated_at"); p != g {
		t.Fatalf("updated_at %v != GET updated_at %v: the ETag would be stale", p, g)
	}
}

func TestResidualUnsettled_3393_Link(t *testing.T) {
	env := newControlLinkEnv(t)
	id := env.newRisk(t)
	keepResidualMoving(t, env, id)
	control := seedControl(t, env.admin, env.tenant)

	body := env.link(t, id, control, http.StatusOK)
	if got := linkedControlIDs(t, body); len(got) != 1 || got[0] != control.String() {
		t.Fatalf("linked_control_ids = %v", got)
	}
	if _, ok := body["residual"]; ok {
		t.Fatalf("answered an unconfirmed residual: %v", body["residual"])
	}
	sameAsGet(t, env, id, body)
}

func TestResidualUnsettled_3393_Unlink(t *testing.T) {
	env := newControlLinkEnv(t)
	id := env.newRisk(t)
	kept, dropped := seedControl(t, env.admin, env.tenant), seedControl(t, env.admin, env.tenant)
	env.link(t, id, kept, http.StatusOK)
	env.link(t, id, dropped, http.StatusOK)
	keepResidualMoving(t, env, id)

	body := env.unlink(t, id, dropped, http.StatusOK)
	if got := linkedControlIDs(t, body); len(got) != 1 || got[0] != kept.String() {
		t.Fatalf("linked_control_ids = %v", got)
	}
	if _, ok := body["residual"]; ok {
		t.Fatalf("answered an unconfirmed residual: %v", body["residual"])
	}
	sameAsGet(t, env, id, body)
}

func TestResidualUnsettled_3393_Patch(t *testing.T) {
	env := newControlLinkEnv(t)
	id := env.newRisk(t)
	env.link(t, id, seedControl(t, env.admin, env.tenant), http.StatusOK)
	keepResidualMoving(t, env, id)

	code, body := env.do(t, http.MethodPatch, "/v1/risks/"+id, env.ownerJWT,
		map[string]any{"inherent_score": map[string]int{"likelihood": 5, "impact": 5}})
	if code != http.StatusOK {
		t.Fatalf("PATCH: status %d: %v", code, body)
	}
	sameAsGet(t, env, id, body)
}
