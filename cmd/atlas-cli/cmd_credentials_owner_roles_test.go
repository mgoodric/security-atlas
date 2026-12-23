package main

import (
	"slices"
	"strings"
	"testing"
)

// parseFlag drives the real --owner-roles flag through cobra's parser, so
// the test sees what the operator's shell produces (comma split, repeats,
// an empty value), then validates it the way RunE does.
func parseFlag(t *testing.T, args ...string) ([]string, error) {
	t.Helper()
	cmd := newCredentialsIssueCmd()
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags(%v): %v", args, err)
	}
	roles, err := cmd.Flags().GetStringSlice("owner-roles")
	if err != nil {
		t.Fatalf("GetStringSlice: %v", err)
	}
	return parseOwnerRoles(roles, cmd.Flags().Changed("owner-roles"))
}

func TestParseOwnerRoles_AcceptsEachCanonicalRole(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"admin", "grc_engineer", "control_owner", "auditor", "viewer"} {
		got, err := parseFlag(t, "--owner-roles", role)
		if err != nil || !slices.Equal(got, []string{role}) {
			t.Errorf("--owner-roles %s = %v, %v; want [%s], nil", role, got, err, role)
		}
	}
}

func TestParseOwnerRoles_CommaAndRepeated(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--owner-roles", "viewer,auditor"},
		{"--owner-roles", "viewer", "--owner-roles", "auditor"},
		{"--owner-roles", "viewer,auditor,viewer"},
	} {
		got, err := parseFlag(t, args...)
		if err != nil || !slices.Equal(got, []string{"viewer", "auditor"}) {
			t.Errorf("%v = %v, %v; want [viewer auditor], nil", args, got, err)
		}
	}
}

func TestParseOwnerRoles_NotSetIsBareKey(t *testing.T) {
	t.Parallel()
	got, err := parseFlag(t)
	if err != nil || got != nil {
		t.Errorf("unset = %v, %v; want nil, nil", got, err)
	}
}

func TestParseOwnerRoles_RejectsFreeTextAndEmpty(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--owner-roles", "security-lead"},
		{"--owner-roles", "Viewer"},
		{"--owner-roles", "viewer,security-lead"},
		{"--owner-roles", ""},
		{"--owner-roles", "viewer,"},
		{"--owner-roles", ","},
		{"--owner-roles", " viewer"},
	} {
		got, err := parseFlag(t, args...)
		if err == nil {
			t.Errorf("%q = %v, nil; want an error", args, got)
			continue
		}
		if !strings.Contains(err.Error(), "admin, grc_engineer, control_owner, auditor, viewer") {
			t.Errorf("%q error %q does not list the five roles", args, err)
		}
	}
}
