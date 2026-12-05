package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/soc2import"
)

// #3147: the flags parse, and `scf` is refused before any connection is
// opened (the DSN below points nowhere).
func TestCatalogDeleteFramework_RefusesSCFBeforeConnecting(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{
		"catalog", "delete-framework", "scf", "--yes", "--delete-tenant-data",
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

func TestPrintDeleteFrameworkPlan(t *testing.T) {
	plan := soc2import.DeleteFrameworkPlan{
		Slug: "stray", Versions: 1, Requirements: 5, Edges: 9,
		TenantData: map[string]int{"framework_scopes.framework_version_id": 2},
	}
	var dry bytes.Buffer
	printDeleteFrameworkPlan(&dry, plan)
	for _, want := range []string{"would delete framework=stray versions=1 requirements=5 edges=9", "tenant data framework_scopes.framework_version_id=2", "dry run: nothing changed"} {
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
