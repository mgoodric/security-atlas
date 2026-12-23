package auditnotes

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/audit/notes"
	"github.com/mgoodric/security-atlas/internal/authz"
)

type fixedAssignments []uuid.UUID

func (f fixedAssignments) AuditPeriodIDsFor(context.Context, string) ([]uuid.UUID, error) {
	return f, nil
}

// #3385: who the thread gives a finding's rating and close to.
func TestSeesFindingState(t *testing.T) {
	t.Parallel()
	period, other := uuid.New(), uuid.New()
	note := notes.Note{AuditPeriodID: period}
	role := func(r authz.Role) credstore.Credential {
		return credstore.Credential{UserID: "user:" + uuid.NewString(), TenantRoles: []string{string(r)}}
	}
	for name, tc := range map[string]struct {
		cred     credstore.Credential
		assigned []uuid.UUID
		want     bool
	}{
		"admin":                         {cred: role(authz.RoleAdmin), want: true},
		"grc_engineer":                  {cred: role(authz.RoleGRCEngineer), want: true},
		"auditor of the period":         {cred: role(authz.RoleAuditor), assigned: []uuid.UUID{period}, want: true},
		"auditor of another period":     {cred: role(authz.RoleAuditor), assigned: []uuid.UUID{other}},
		"auditor with no assignment":    {cred: role(authz.RoleAuditor)},
		"control owner":                 {cred: role(authz.RoleControlOwner)},
		"viewer":                        {cred: role(authz.RoleViewer)},
		"assignment without the role":   {cred: role(authz.RoleViewer), assigned: []uuid.UUID{period}},
		"a key is not an assigned user": {cred: credstore.Credential{UserID: "key_x", TenantRoles: []string{string(authz.RoleAuditor)}}, assigned: []uuid.UUID{period}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := (&Handler{}).WithAssignments(fixedAssignments(tc.assigned))
			actor, err := h.findingActor(context.Background(), tc.cred)
			if err != nil {
				t.Fatalf("findingActor: %v", err)
			}
			if got := seesFindingState(tc.cred, actor, note); got != tc.want {
				t.Errorf("seesFindingState = %v, want %v", got, tc.want)
			}
		})
	}
}
