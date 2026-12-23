package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/frameworkversion"
	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

// #3147: the flags parse, and `scf` is refused before any connection is
// opened (the DSN below points nowhere).
func TestCatalogDeleteFramework_RefusesSCFBeforeConnecting(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"catalog", "delete-framework", "scf", "--confirm-digest", "5-0123456789ab", "--delete-tenant-data",
		"--dsn", "postgres://unused@127.0.0.1:1/unused",
	})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil || strings.Contains(err.Error(), "unknown flag") || !strings.Contains(err.Error(), "control spine") {
		t.Fatalf("err = %v, want the control-spine refusal", err)
	}
}

func TestCatalogDeleteFramework_RejectsEmptyConfirmation(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"catalog", "delete-framework", "stray", "--confirm-digest", "", "--dsn", "postgres://unused@127.0.0.1:1/unused"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "must be the digest") {
		t.Fatalf("err = %v, want the empty-digest refusal", err)
	}
}

func TestPrintDeleteFrameworkPlan(t *testing.T) {
	plan := frameworkversion.DeletePlan{
		Slug: "stray",
		Plan: tenantpurge.ClosurePlan{
			Tables: []tenantpurge.ClosureTable{
				{Table: "frameworks", Rows: 1},
				{Table: "framework_scopes", Rows: 2, TenantRows: 2},
				{Table: "audit_periods", Rows: 1, TenantRows: 1, Retained: tenantpurge.RetainedDeleteTrigger},
			},
			Nulled: []tenantpurge.NulledColumn{{Table: "frameworks.latest_version_id", Rows: 1}},
			Triggers: []tenantpurge.UserTrigger{
				{Table: "framework_scopes", Trigger: "fs_audit", Events: "DELETE,UPDATE"},
				{Table: "audit_periods", Trigger: "ap_guard", Events: "DELETE", DeleteGuard: true},
			},
		},
		Digest: "4-0123456789ab",
	}
	var dry bytes.Buffer
	printDeleteFrameworkPlan(&dry, plan)
	for _, want := range []string{
		"would delete framework=stray total_rows=4",
		"framework_scopes rows=2 tenant_rows=2",
		"audit_periods rows=1 tenant_rows=1 retained=",
		"frameworks.latest_version_id: 1 row(s)",
		"trigger fs_audit on framework_scopes fires on DELETE,UPDATE;",
		"trigger ap_guard on audit_periods fires on DELETE (delete guard);",
		"dry run: nothing changed; to delete, pass --confirm-digest 4-0123456789ab\n",
	} {
		if !strings.Contains(dry.String(), want) {
			t.Errorf("dry-run output missing %q:\n%s", want, dry.String())
		}
	}
	plan.Deleted = true
	var done bytes.Buffer
	printDeleteFrameworkPlan(&done, plan)
	if !strings.HasPrefix(done.String(), "deleted framework=stray") || strings.Contains(done.String(), "dry run") {
		t.Errorf("executed output wrong:\n%s", done.String())
	}
}

// A dry run that needs consent says so in the hint.
func TestPrintDeleteFrameworkPlan_ConsentHint(t *testing.T) {
	plan := frameworkversion.DeletePlan{
		Slug:         "stray",
		Plan:         tenantpurge.ClosurePlan{Tables: []tenantpurge.ClosureTable{{Table: "framework_scopes", Rows: 1, TenantRows: 1}}},
		Digest:       "1-0123456789ab",
		NeedsConsent: true,
	}
	var out bytes.Buffer
	printDeleteFrameworkPlan(&out, plan)
	if want := "pass --confirm-digest 1-0123456789ab --delete-tenant-data\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output missing %q:\n%s", want, out.String())
	}
}

// A plan with a blocker prints each one and no command to run: the hint would
// send the operator into a refusal (#3172).
func TestPrintDeleteFrameworkPlan_BlockedHasNoHint(t *testing.T) {
	plan := frameworkversion.DeletePlan{
		Slug:     "stray",
		Plan:     tenantpurge.ClosurePlan{Tables: []tenantpurge.ClosureTable{{Table: "frameworks", Rows: 1}}},
		Digest:   "1-0123456789ab",
		Blockers: []string{"2 active tenant overlay edge(s) on its requirements; retire them first", "tenant rows in tables that are never deleted from or changed (audit_periods: 1)"},
	}
	var out bytes.Buffer
	printDeleteFrameworkPlan(&out, plan)
	for _, want := range []string{"BLOCKED: 2 active tenant overlay edge(s)", "BLOCKED: tenant rows in tables that are never deleted from"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "--confirm-digest") || strings.Contains(out.String(), "to delete, pass") {
		t.Errorf("a blocked plan printed a delete command:\n%s", out.String())
	}
}
