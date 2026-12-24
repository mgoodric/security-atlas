package authz_test

import (
	"context"
	"testing"

	"github.com/mgoodric/security-atlas/internal/authz"
)

// Uploading a control bundle takes a role. A machine actor that holds none
// is refused, as a person is; system.rego has no carve-out for it.

// TestSlice196_MachineActorUploadBundleNeedsARole is the machine case.
func TestSlice196_MachineActorUploadBundleNeedsARole(t *testing.T) {
	t.Parallel()
	e := engine(t)
	d, err := e.Decide(context.Background(), authz.Input{
		User: authz.UserInput{
			ID:    "oauth_client:0e3b4a7e-1111-2222-3333-444455556666",
			Roles: nil, // OAuth client_credentials has no per-tenant roles
			Attrs: map[string]interface{}{
				"is_machine_actor": true,
			},
		},
		TenantID: "00000000-0000-4000-8000-000000000001",
		Action:   "upload-bundle",
		Resource: authz.ResourceInput{Type: "controls"},
		Request: authz.RequestInput{
			Method: "POST",
			Path:   "/v1/controls:upload-bundle",
		},
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if d.Allow {
		t.Fatalf("expected deny on machine-actor upload-bundle without a role, got allow")
	}
}

// TestSlice196_HumanActorUploadBundleStillRoleGated is the regression
// guard: a HUMAN actor (is_machine_actor=false) with no roles must NOT
// get the machine-actor carve-out — they still hit default-deny. If
// this test passes when system.rego is over-broad (e.g., dropping the
// is_machine_actor predicate), the carve-out has accidentally opened
// upload-bundle to every authenticated human.
func TestSlice196_HumanActorUploadBundleStillRoleGated(t *testing.T) {
	t.Parallel()
	e := engine(t)
	d, err := e.Decide(context.Background(), authz.Input{
		User: authz.UserInput{
			ID:    "11111111-2222-3333-4444-555555555555",
			Roles: nil,
			Attrs: map[string]interface{}{
				"is_machine_actor": false,
			},
		},
		TenantID: "00000000-0000-4000-8000-000000000001",
		Action:   "upload-bundle",
		Resource: authz.ResourceInput{Type: "controls"},
		Request: authz.RequestInput{
			Method: "POST",
			Path:   "/v1/controls:upload-bundle",
		},
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if d.Allow {
		t.Fatalf("expected deny on human-actor upload-bundle without role, got allow")
	}
}

// TestSlice196_MachineActorUploadBundleDeniedOnOtherResource is the
// other regression guard: a machine actor cannot use upload-bundle to
// write to ANY resource type — the carve-out is scoped to controls.
// If this test passes when system.rego widens the resource match
// (e.g., dropping the resource.type predicate), every resource type
// would suddenly be machine-uploadable.
func TestSlice196_MachineActorUploadBundleDeniedOnOtherResource(t *testing.T) {
	t.Parallel()
	e := engine(t)
	d, err := e.Decide(context.Background(), authz.Input{
		User: authz.UserInput{
			ID:    "oauth_client:0e3b4a7e-1111-2222-3333-444455556666",
			Roles: nil,
			Attrs: map[string]interface{}{
				"is_machine_actor": true,
			},
		},
		TenantID: "00000000-4000-4000-8000-000000000001",
		Action:   "upload-bundle",
		Resource: authz.ResourceInput{Type: "policies"},
		Request: authz.RequestInput{
			Method: "POST",
			Path:   "/v1/policies:upload-bundle",
		},
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if d.Allow {
		t.Fatalf("expected deny on machine-actor upload-bundle policies, got allow — carve-out leaked to non-controls resource")
	}
}
