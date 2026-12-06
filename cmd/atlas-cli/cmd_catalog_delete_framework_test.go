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
		"catalog", "delete-framework", "scf", "--confirm-rows", "5", "--delete-tenant-data",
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

func TestCatalogDeleteFramework_RejectsNonPositiveConfirmation(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"catalog", "delete-framework", "stray", "--confirm-rows", "0", "--dsn", "postgres://unused@127.0.0.1:1/unused"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "positive row count") {
		t.Fatalf("err = %v, want the positive-count refusal", err)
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
			Nulled: []tenantpurge.Count{{Table: "frameworks.latest_version_id", Rows: 1}},
		},
	}
	var dry bytes.Buffer
	printDeleteFrameworkPlan(&dry, plan)
	for _, want := range []string{
		"would delete framework=stray total_rows=4",
		"framework_scopes rows=2 tenant_rows=2",
		"audit_periods rows=1 tenant_rows=1 retained=",
		"frameworks.latest_version_id: 1 row(s)",
		"dry run: nothing changed; to delete, pass --confirm-rows 4",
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
