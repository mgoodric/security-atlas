package connectors_test

import (
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
)

func TestRegistryRoles(t *testing.T) {
	h := newHarness(t)
	c, done := h.client(t)
	defer done()

	labelled := func(label string) string {
		_, bearer, err := h.srv.IssueBootstrapOwnerCredential(tenantA, []string{label})
		if err != nil {
			t.Fatalf("issue %s key: %v", label, err)
		}
		return bearer
	}
	_, admin, err := h.srv.IssueBootstrapAdminCredential(tenantA)
	if err != nil {
		t.Fatalf("issue admin key: %v", err)
	}

	const ok, no = codes.OK, codes.PermissionDenied
	for _, tc := range []struct {
		name, bearer   string
		register, list codes.Code
	}{
		{"unlabelled", h.bearer, ok, ok},
		{"admin", admin, ok, ok},
		{"grc_engineer", labelled("grc_engineer"), ok, ok},
		{"control_owner", labelled("control_owner"), ok, no},
		{"viewer", labelled("viewer"), no, no},
		{"auditor", labelled("auditor"), no, no},
		{"free text", labelled("platform-eng"), no, no},
	} {
		_, err := c.Register(authCtx(tc.bearer), &connectorsv1.RegisterRequest{
			Name: "example-connector", Version: "v0.0.1", InstanceId: tc.name,
			SupportedKinds: []string{"sast.scan_result.v1"}, ProfilesSupported: []string{"push"},
		})
		if status.Code(err) != tc.register {
			t.Errorf("%s: Register = %v; want %s", tc.name, err, tc.register)
		}
		_, err = c.List(authCtx(tc.bearer), &connectorsv1.ListRequest{})
		if status.Code(err) != tc.list {
			t.Errorf("%s: List = %v; want %s", tc.name, err, tc.list)
		}
	}
}
