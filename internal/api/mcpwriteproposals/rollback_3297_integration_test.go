//go:build integration

// #3297: a confirm that fails after its applier has written leaves nothing
// behind, and the proposal can then be approved again or rejected.

package mcpwriteproposals_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// failApply makes the state flip of proposal id fail, after its applier has
// run. The returned func reports how many of those failed flips could see the
// applier's write; a sequence keeps the count through the rollback.
func (f filing) failApply(id, written string) (seen func() int, restore func()) {
	f.t.Helper()
	name := "fail_3297_" + strings.ReplaceAll(id, "-", "")
	f.exec(`CREATE SEQUENCE ` + name)
	f.exec(`GRANT USAGE ON SEQUENCE ` + name + ` TO atlas_app`)
	f.exec(fmt.Sprintf(`CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF %[2]s THEN PERFORM nextval('%[1]s'); END IF;
			RAISE EXCEPTION 'forced failure';
		END $$`, name, written))
	f.exec(fmt.Sprintf(`CREATE TRIGGER %[1]s BEFORE UPDATE ON mcp_write_proposals
		FOR EACH ROW WHEN (NEW.id = '%[2]s' AND NEW.state = 'applied')
		EXECUTE FUNCTION %[1]s()`, name, id))
	restore = func() {
		f.exec(`DROP TRIGGER IF EXISTS ` + name + ` ON mcp_write_proposals`)
		f.exec(`DROP FUNCTION IF EXISTS ` + name + `()`)
		f.exec(`DROP SEQUENCE IF EXISTS ` + name)
	}
	f.t.Cleanup(restore)
	seen = func() int {
		return f.count(`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM ` + name)
	}
	return seen, restore
}

func TestRollback3297_FailedConfirmLeavesNothing(t *testing.T) {
	f := newFiling(t)
	admin := f.admin3229()
	child := seedLinkRisk(t, f.admin, f.tenant, "team")
	linked := seedLinkRisk(t, f.admin, f.tenant, "team")
	link := `EXISTS (SELECT 1 FROM risk_aggregations WHERE parent_risk_id = '%s' AND child_risk_id = '%s')`

	// written is SQL that holds once the proposal id has been applied.
	record := func(id string) string {
		return fmt.Sprintf(`EXISTS (SELECT 1 FROM evidence_records
			WHERE tenant_id = '%s' AND idempotency_key = 'mcp-proposal:%s')`, f.tenant, id)
	}
	cases := []struct {
		tool, input string
		written     func(id string) string
	}{
		{"push_evidence", fmt.Sprintf(
			`{"control_id":%q,"kind":"manual.attestation.v1","result":"pass","payload":{"attestor":"a","statement":"s"}}`,
			f.controlID), record},
		{"update_control_state", fmt.Sprintf(`{"control_id":%q,"state":"fail","rationale":"r"}`, f.controlID), record},
		{"create_risk", `{"title":"rollback 3297","category":"operational"}`, func(string) string {
			return fmt.Sprintf(`EXISTS (SELECT 1 FROM risks WHERE tenant_id = '%s' AND title = 'rollback 3297')`, f.tenant)
		}},
		{"update_risk_treatment", fmt.Sprintf(`{"risk_id":%q,"treatment":"avoid"}`, f.riskID), func(string) string {
			return fmt.Sprintf(`EXISTS (SELECT 1 FROM risks WHERE id = '%s' AND treatment = 'avoid')`, f.riskID)
		}},
		{"link_child_risks", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_ids":[%q]}`, f.riskID, child),
			func(string) string { return fmt.Sprintf(link, f.riskID, child) }},
		{"unlink_child_risk", fmt.Sprintf(`{"parent_risk_id":%q,"child_risk_id":%q}`, f.riskID, linked),
			func(string) string { return "NOT " + fmt.Sprintf(link, f.riskID, linked) }},
	}
	f.exec(`INSERT INTO risk_aggregations (tenant_id, parent_risk_id, child_risk_id) VALUES ($1, $2, $3)`,
		f.tenant, f.riskID, linked)

	holds := func(sql string) bool { return f.count(`SELECT (`+sql+`)::int`) == 1 }
	// fail files tool and fails its confirm, sent with the review version as
	// the web app sends it.
	fail := func(t *testing.T, tool, input string, written func(string) string) (string, func()) {
		t.Helper()
		id := f.mustFile(tool, input)
		before := f.program()
		seen, restore := f.failApply(id, written(id))
		if status, body := f.confirm(admin, id); status < 500 {
			t.Fatalf("confirm: %d %s; want the forced failure", status, body)
		}
		if n := seen(); n != 1 {
			t.Fatalf("%d of 1 failures came after the write", n)
		}
		if after := f.program(); after != before {
			t.Errorf("rows changed:\n%s\n%s", before, after)
		}
		if holds(written(id)) {
			t.Errorf("the write outlived the failed confirm")
		}
		if state, rows := f.proposalState(id), f.decisionRows(id); state != "ai_proposed" || rows != "" {
			t.Errorf("state %q, decision rows %q; want pending and none", state, rows)
		}
		return id, restore
	}

	for _, tc := range cases {
		t.Run(tc.tool+"/reject", func(t *testing.T) {
			id, restore := fail(t, tc.tool, tc.input, tc.written)
			defer restore()
			if status, body := f.reject(admin, id, "no"); status != http.StatusOK {
				t.Fatalf("reject: %d %s", status, body)
			}
			if holds(tc.written(id)) {
				t.Errorf("a rejected proposal's write is in effect")
			}
		})
		t.Run(tc.tool+"/retry", func(t *testing.T) {
			id, restore := fail(t, tc.tool, tc.input, tc.written)
			restore()
			if status, body := f.approve(admin, id, f.review(admin, id)); status != http.StatusOK {
				t.Fatalf("retry: %d %s", status, body)
			}
			if !holds(tc.written(id)) {
				t.Errorf("the retry wrote nothing")
			}
			if tc.tool == "push_evidence" || tc.tool == "update_control_state" {
				if n := f.count(`SELECT count(*) FROM evidence_records WHERE tenant_id = $1 AND idempotency_key = $2`,
					f.tenant, "mcp-proposal:"+uuid.MustParse(id).String()); n != 1 {
					t.Errorf("%d records after the retry, want 1", n)
				}
			}
		})
	}
}
