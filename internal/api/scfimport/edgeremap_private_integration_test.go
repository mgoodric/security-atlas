//go:build integration

package scfimport_test

// #3264: the crosswalk remap queue is a catalog act, so an organisation's
// private requirement is never queued, approved, shown or returned by it.
// The fixtures are the #1777 ones (edgeremap_integration_test.go) plus a
// private framework of another tenant mapped onto release-A anchors. The
// store always runs on the app role.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/api/scfimport"
	"github.com/mgoodric/security-atlas/internal/crosswalkremap"
)

// privateEdge is one private requirement's edge on a release-A anchor.
type privateEdge struct {
	tenant, requirement, edge, anchor uuid.UUID
}

// seedPrivateEdges gives a new tenant its own framework with one requirement
// mapped to each release-A anchor code.
func seedPrivateEdges(t *testing.T, admin *pgxpool.Pool, codes ...string) map[string]privateEdge {
	t.Helper()
	ctx := context.Background()
	tenant, framework, version := uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed private framework: %v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO frameworks (id, tenant_id, name, slug, issuer) VALUES ($1, $2, 'private 3264', $3, 'test')`,
		framework, tenant, "private-3264-"+framework.String())
	exec(`INSERT INTO framework_versions (id, tenant_id, framework_id, version, status) VALUES ($1, $2, $3, '1', 'legacy')`,
		version, tenant, framework)
	t.Cleanup(func() {
		for _, stmt := range []string{
			`DELETE FROM framework_requirements WHERE framework_version_id = $1`,
			`DELETE FROM framework_versions WHERE id = $1`,
		} {
			if _, err := admin.Exec(ctx, stmt, version); err != nil {
				t.Errorf("cleanup %q: %v", stmt, err)
			}
		}
		if _, err := admin.Exec(ctx, `DELETE FROM frameworks WHERE id = $1`, framework); err != nil {
			t.Errorf("cleanup private framework: %v", err)
		}
	})
	out := map[string]privateEdge{}
	for _, code := range codes {
		e := privateEdge{tenant: tenant, requirement: uuid.New(), edge: uuid.New(), anchor: anchorID(t, admin, edgeReleaseA, code)}
		exec(`INSERT INTO framework_requirements (id, tenant_id, framework_version_id, code, title) VALUES ($1, $2, $3, $4, 'private')`,
			e.requirement, tenant, version, "PRIV-"+code)
		exec(`INSERT INTO fw_to_scf_edges (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution, rationale)
			VALUES ($1, $2, $3, 'equal', 1, 'org_internal', 'private rationale')`, e.edge, e.requirement, e.anchor)
		out[code] = e
	}
	return out
}

// seedPrivateProposal inserts the proposal an earlier release of the importer
// queued for a private edge; the importer no longer does.
func seedPrivateProposal(t *testing.T, admin *pgxpool.Pool, e privateEdge, scfID, successor, status string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO scf_edge_remap_proposals
			(id, edge_id, legacy_anchor_id, legacy_scf_id, legacy_release,
			 target_framework_version_id, target_release, class, status, successor_scf_ids)
		SELECT $1, $2, $3, $4, $5, fv.id, fv.version, 'unchanged', $6, ARRAY[$7::text]
		FROM framework_versions fv WHERE fv.version = $8`,
		id, e.edge, e.anchor, scfID, edgeReleaseA, status, successor, edgeReleaseB); err != nil {
		t.Fatalf("seed private proposal on %s: %v", scfID, err)
	}
	return id
}

func countRowsOf(t *testing.T, admin *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v\n%s", err, sql)
	}
	return n
}

func TestEdgeRemapPrivate_ImportNeitherQueuesNorCarriesAPrivateEdge(t *testing.T) {
	var private map[string]privateEdge
	// TRM-01 keeps its code and title, so a catalog edge on it is carried.
	admin, _ := setupEdgeRemap(t, func(admin *pgxpool.Pool) {
		private = seedPrivateEdges(t, admin, "TRM-01", "TRM-02")
	})

	if got := edgeProposals(t, admin)["R-01"].status; got != "approved" {
		t.Fatalf("catalog edge R-01 status = %s; want approved (carried)", got)
	}
	report, err := scfimport.QueueEdgeRemapProposals(context.Background(), admin)
	if err != nil || report.PrivateLeftOut != len(private) {
		t.Errorf("private edges left out = %d, %v; want %d", report.PrivateLeftOut, err, len(private))
	}
	for code, e := range private {
		if n := countRowsOf(t, admin, `SELECT count(*) FROM scf_edge_remap_proposals WHERE edge_id = $1`, e.edge); n != 0 {
			t.Errorf("%s: %d proposals queued for the private edge; want 0", code, n)
		}
		if n := countRowsOf(t, admin, `SELECT count(*) FROM fw_to_scf_edges WHERE framework_requirement_id = $1`, e.requirement); n != 1 {
			t.Errorf("%s: private requirement has %d edges; want only its own", code, n)
		}
	}
}

func TestEdgeRemapPrivate_BulkApprovesAndReportsOnlyCatalogProposals(t *testing.T) {
	admin, app := setupEdgeRemap(t, nil)
	ctx := context.Background()
	private := seedPrivateEdges(t, admin, "TRM-03", "TRM-05")
	approvable := seedPrivateProposal(t, admin, private["TRM-03"], "TRM-03", "TRM-31", "open")
	// This one could only be skipped, with a reason that names the
	// requirement: it already maps to the successor.
	blocked := private["TRM-05"]
	if _, err := admin.Exec(ctx, `
		INSERT INTO fw_to_scf_edges (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution)
		VALUES (gen_random_uuid(), $1, $2, 'equal', 1, 'org_internal')`,
		blocked.requirement, anchorID(t, admin, edgeReleaseB, "TRM-41")); err != nil {
		t.Fatalf("seed existing edge: %v", err)
	}
	skippable := seedPrivateProposal(t, admin, blocked, "TRM-05", "TRM-41", "open")
	// One catalog proposal for bulk to approve (see BulkApprovesUnchangedOnly).
	catalog := edgeProposals(t, admin)["R-02"].id
	if _, err := admin.Exec(ctx, `UPDATE scf_edge_remap_proposals SET class = 'unchanged' WHERE id = $1`, catalog); err != nil {
		t.Fatalf("reclass R-02: %v", err)
	}

	store := crosswalkremap.NewStore(app)
	listed, err := store.List(ctx, "unchanged", crosswalkremap.StatusOpen)
	if err != nil || len(listed) != 1 || listed[0].ID != catalog {
		t.Fatalf("list = %+v, %v; want only R-02", listed, err)
	}
	// Naming the private proposals too approves nothing of theirs, and each
	// reads as an id that does not exist.
	res, err := store.BulkApproveUnchanged(ctx, append(shownNow(t, app, catalog),
		crosswalkremap.Shown{ProposalID: approvable, ContentDigest: "d"},
		crosswalkremap.Shown{ProposalID: skippable, ContentDigest: "d"}), uuid.NewString())
	if err != nil {
		t.Fatalf("bulk: %v", err)
	}
	if res.ApprovedCount != 1 || res.Approved[0].ProposalID != catalog || len(res.Skipped) != 2 {
		t.Errorf("bulk = %+v; want R-02 approved and the two private ids skipped", res)
	}
	for _, s := range res.Skipped {
		if s.Reason != "proposal not found" {
			t.Errorf("private id skipped as %q; want proposal not found", s.Reason)
		}
	}
	// The ids were the caller's own input; nothing else may show.
	res.Skipped = nil
	body, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	secrets := []string{"TRM-03", "TRM-31", "TRM-05", "TRM-41"}
	for _, e := range private {
		secrets = append(secrets, e.edge.String(), e.requirement.String())
		if n := countRowsOf(t, admin, `SELECT count(*) FROM fw_to_scf_edges WHERE framework_requirement_id = $1 AND crosswalk_source LIKE 'scf-remap:%'`, e.requirement); n != 0 {
			t.Errorf("bulk wrote %d edges to a private requirement", n)
		}
	}
	for _, s := range secrets {
		if strings.Contains(string(body), s) {
			t.Errorf("bulk result holds private %s: %s", s, body)
		}
	}
}

func TestEdgeRemapPrivate_DecideTreatsAPrivateProposalAsAbsent(t *testing.T) {
	admin, app := setupEdgeRemap(t, nil)
	ctx := context.Background()
	private := seedPrivateEdges(t, admin, "TRM-03", "TRM-05")
	ids := []string{
		seedPrivateProposal(t, admin, private["TRM-03"], "TRM-03", "TRM-31", "open"),
		// A decided one must not say so either.
		seedPrivateProposal(t, admin, private["TRM-05"], "TRM-05", "TRM-41", "kept_legacy"),
	}
	store := crosswalkremap.NewStore(app)
	for _, id := range ids {
		for _, decision := range []string{crosswalkremap.StatusApproved, crosswalkremap.StatusRejected, crosswalkremap.StatusKeptLegacy} {
			_, err := store.Decide(ctx, crosswalkremap.DecideInput{ProposalID: id, ContentDigest: "d", Decision: decision, DecidedBy: uuid.NewString()})
			if !errors.Is(err, crosswalkremap.ErrNotFound) {
				t.Errorf("%s on a private proposal: err=%v; want ErrNotFound", decision, err)
			}
		}
		if n := countRowsOf(t, admin, `SELECT count(*) FROM scf_edge_remap_decisions WHERE proposal_id = $1`, id); n != 0 {
			t.Errorf("%d decisions recorded on a private proposal", n)
		}
	}
	for code, e := range private {
		if n := countRowsOf(t, admin, `SELECT count(*) FROM fw_to_scf_edges WHERE framework_requirement_id = $1`, e.requirement); n != 1 {
			t.Errorf("%s: private requirement has %d edges; want only its own", code, n)
		}
	}
}

func TestEdgeRemapPrivate_AppRoleCannotReadPrivateQueueRows(t *testing.T) {
	admin, app := setupEdgeRemap(t, nil)
	ctx := context.Background()
	e := seedPrivateEdges(t, admin, "TRM-03")["TRM-03"]
	id := seedPrivateProposal(t, admin, e, "TRM-03", "TRM-31", "rejected")
	// History an earlier release could have recorded.
	if _, err := admin.Exec(ctx, `
		INSERT INTO scf_edge_remap_decisions
			(proposal_id, decision, legacy_edge_id, legacy_anchor_id, legacy_scf_id, legacy_release, decided_by)
		VALUES ($1, 'rejected', $2, $3, 'TRM-03', $4, 'someone')`, id, e.edge, e.anchor, edgeReleaseA); err != nil {
		t.Fatalf("seed private decision: %v", err)
	}

	for name, tenant := range map[string]string{"no tenant": "", "another tenant": uuid.NewString(), "owning tenant": e.tenant.String()} {
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
			t.Fatalf("set tenant: %v", err)
		}
		for table, sql := range map[string]string{
			"proposals": `SELECT count(*) FILTER (WHERE id = $1), count(*) FILTER (WHERE id <> $1) FROM scf_edge_remap_proposals`,
			"decisions": `SELECT count(*) FILTER (WHERE proposal_id = $1), count(*) FILTER (WHERE proposal_id <> $1) FROM scf_edge_remap_decisions`,
		} {
			var private, catalog int
			if err := tx.QueryRow(ctx, sql, id).Scan(&private, &catalog); err != nil {
				t.Fatalf("%s, %s: %v", name, table, err)
			}
			if private != 0 || catalog == 0 {
				t.Errorf("%s, %s: %d private and %d catalog rows visible; want 0 private and the catalog ones", name, table, private, catalog)
			}
		}
		_ = tx.Rollback(ctx)
	}
}
