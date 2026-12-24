//go:build integration

// A connector registry call with a key bound to a user follows that
// user's live roles, within the key's label.
//
// Requires DATABASE_URL_APP (atlas_app, RLS) and DATABASE_URL (BYPASSRLS).
package api_test

import (
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
	"github.com/mgoodric/security-atlas/internal/api/liveroletest"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
)

func TestConnectorRegistryRoles_BoundKey(t *testing.T) {
	e := newEnv3211(t, nil, nil)
	conn := e.h.dial(t)
	t.Cleanup(func() { _ = conn.Close() })
	c := connectorsv1.NewConnectorRegistryServiceClient(conn)

	const ok, no = codes.OK, codes.PermissionDenied
	for _, tc := range []struct {
		name           string
		live, label    []string
		register, list codes.Code
	}{
		{"grc_engineer owner", []string{"grc_engineer"}, nil, ok, ok},
		{"admin owner", []string{"admin"}, nil, ok, ok},
		{"control_owner owner", []string{"control_owner"}, nil, ok, no},
		{"viewer owner", []string{"viewer"}, nil, no, no},
		{"owner with no role", nil, nil, no, no},
		{"viewer key of grc_engineer", []string{"grc_engineer"}, []string{"viewer"}, no, no},
		{"admin label, viewer owner", []string{"viewer"}, []string{"admin"}, no, no},
	} {
		var user uuid.UUID
		if tc.live == nil {
			user = e.seedUser(t)
		} else {
			user = liveroletest.Seed(t, e.tenant, tc.live...)
		}
		_, token := e.ownedKey(t, user, apikeystore.IssueInput{OwnerRoles: tc.label})
		req := registerReq()
		req.InstanceId = tc.name
		_, err := c.Register(bearerCtx(token), req)
		if status.Code(err) != tc.register {
			t.Errorf("%s: Register = %v; want %s", tc.name, err, tc.register)
		}
		_, err = c.List(bearerCtx(token), &connectorsv1.ListRequest{})
		if status.Code(err) != tc.list {
			t.Errorf("%s: List = %v; want %s", tc.name, err, tc.list)
		}
	}
}
