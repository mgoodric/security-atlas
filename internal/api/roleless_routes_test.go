package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/authz"
)

// A caller with no role in the current tenant is allowed only the two reads
// the web's "no role" page makes, over every route the router mounts, whether
// it is a person or a machine actor. Paths under an authz-exempt prefix never
// reach the policy and are skipped.
func TestPolicyRoutesForCallerWithoutRole(t *testing.T) {
	t.Setenv("ATLAS_TEST_MODE", "1")
	routes := walkRoutes(t, routeWalkServer(t))
	engine, err := authz.NewEngine(context.Background(), authz.NoopRolesResolver{})
	if err != nil {
		t.Fatalf("authz.NewEngine: %v", err)
	}
	// Real values, so rules that match on a UUID or a kind are exercised.
	kind := strings.NewReplacer("{kind}", "current")
	param := regexp.MustCompile(`\{[^}]*\}`)
	selfReads := []string{"GET /v1/me", "GET /v1/me/tenants"}
	for _, tc := range []struct {
		name    string
		machine bool
		want    []string
	}{
		{"person", false, selfReads},
		{"machine", true, slices.Clone(selfReads)},
	} {
		var allowed []string
		for _, rt := range routes {
			method, path, _ := strings.Cut(rt, " ")
			if slices.ContainsFunc(authzExemptPrefixes, func(p string) bool { return strings.HasPrefix(path, p) }) {
				continue
			}
			path = param.ReplaceAllString(kind.Replace(path), "00000000-0000-0000-0000-000000000003")
			req, err := http.NewRequest(method, path, nil)
			if err != nil {
				t.Fatalf("%s: %v", rt, err)
			}
			in := authz.BuildInput(req, nil)
			in.TenantID = "00000000-0000-0000-0000-000000000001"
			in.User.ID = "user:00000000-0000-0000-0000-000000000002"
			// A request with no credential reads as a machine actor, so
			// state which this pass is.
			in.User.Attrs["is_machine_actor"] = tc.machine
			d, err := engine.Decide(context.Background(), in)
			if err != nil {
				t.Fatalf("%s: Decide: %v", rt, err)
			}
			if d.Allow {
				allowed = append(allowed, method+" "+path)
			}
		}
		slices.Sort(allowed)
		slices.Sort(tc.want)
		if !slices.Equal(allowed, tc.want) {
			t.Errorf("%s without a role is allowed:\n%s\nwant:\n%s", tc.name, strings.Join(allowed, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}
