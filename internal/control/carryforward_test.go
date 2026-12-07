package control

import (
	"strings"
	"testing"
)

// Every statement takes the same three arguments, whatever the table's keys:
// an argument list tied to the statement text is what broke the first run.
func TestCarryForwardSQL_ThreeArgumentsEveryTable(t *testing.T) {
	t.Parallel()
	for _, spec := range carryForwardSpecs {
		count, move := carryForwardSQL(spec)
		for name, sql := range map[string]string{"count": count, "move": move} {
			for _, p := range []string{"$1", "$2", "$3"} {
				if !strings.Contains(sql, p) {
					t.Errorf("%s %s statement does not reference %s:\n%s", spec.table, name, p, sql)
				}
			}
			if strings.Contains(sql, "$4") {
				t.Errorf("%s %s statement references $4:\n%s", spec.table, name, sql)
			}
		}
	}
}

func TestCarryForwardSQL_Shapes(t *testing.T) {
	t.Parallel()
	byTable := map[string]carryForwardSpec{}
	for _, s := range carryForwardSpecs {
		byTable[s.table] = s
	}

	_, move := carryForwardSQL(byTable["risk_control_links"])
	for _, want := range []string{
		"UPDATE risk_control_links o SET control_id = $3",
		"NOT EXISTS (SELECT 1 FROM risk_control_links n WHERE n.tenant_id = o.tenant_id AND n.control_id = $3 AND n.risk_id = o.risk_id)",
	} {
		if !strings.Contains(move, want) {
			t.Errorf("risk_control_links move lacks %q:\n%s", want, move)
		}
	}

	// A table keyed on (tenant, control) alone still guards a successor row.
	_, move = carryForwardSQL(byTable["control_owner_assignments"])
	if !strings.Contains(move, "NOT EXISTS (SELECT 1 FROM control_owner_assignments n WHERE n.tenant_id = o.tenant_id AND n.control_id = $3)") {
		t.Errorf("owner move does not keep the successor's own owner:\n%s", move)
	}

	// A table with no unique key over the control has no collision guard.
	_, move = carryForwardSQL(byTable["exceptions"])
	if strings.Contains(move, "FROM exceptions n") {
		t.Errorf("exceptions move has a collision guard it does not need:\n%s", move)
	}

	// The target column of decision_controls is target_id.
	_, move = carryForwardSQL(byTable["decision_controls"])
	if !strings.Contains(move, "SET target_id = $3") {
		t.Errorf("decision_controls move does not set target_id:\n%s", move)
	}

	// The insert-only table is copied, never updated.
	_, move = carryForwardSQL(byTable["incident_controls"])
	if !strings.HasPrefix(move, "INSERT INTO incident_controls (tenant_id, control_id, incident_id, linked_at, linked_by) SELECT") ||
		!strings.HasSuffix(move, "ON CONFLICT DO NOTHING") || strings.Contains(move, "UPDATE") {
		t.Errorf("incident_controls is not a copy:\n%s", move)
	}

	// Rows under a frozen audit period are excluded from the count and the move.
	for _, table := range []string{"action_plan_controls"} {
		count, move := carryForwardSQL(byTable[table])
		for name, sql := range map[string]string{"count": count, "move": move} {
			if !strings.Contains(sql, "ap.status = 'frozen'") {
				t.Errorf("%s %s statement does not exclude frozen periods:\n%s", table, name, sql)
			}
		}
	}
}

// The keep list is the decision log's table: evidence and the other
// append-only or frozen records must never appear in the move set.
func TestCarryForwardTables_NeverMovesTheKeepList(t *testing.T) {
	t.Parallel()
	moved := map[string]bool{}
	for _, name := range CarryForwardTables() {
		moved[name] = true
	}
	for _, kept := range []string{
		"evidence_records", "evidence_freshness", "control_evaluations", "control_drift_snapshots",
		"walkthroughs", "checklist_items",
		"populations", "audit_period_frozen_controls", "policies", "control_manifest_revisions",
		"scf_remap_proposals", "scf_remap_decisions", "stock_control_holdbacks",
	} {
		if moved[kept] {
			t.Errorf("%s is in the carry-forward move set", kept)
		}
	}
}
