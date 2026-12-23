package adminauditlog

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
)

// A key capped to one audit-log role does not pass on the owner's other one
// (#3223). No database: a capped key is decided from its capped live roles.
func TestCallerAllowedUnifiedHonoursKeyCap(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cap, live []string
		want      bool
	}{
		"capped auditor, owner only grc_engineer": {[]string{"auditor"}, nil, false},
		"capped auditor, owner auditor":           {[]string{"auditor"}, []string{"auditor"}, true},
		// #3268: an owner who is only an admin gets the whole cap.
		"capped to both, owner admin":  {[]string{"auditor", "grc_engineer"}, []string{"auditor", "grc_engineer"}, true},
		"capped to both, no live role": {[]string{"auditor", "grc_engineer"}, nil, false},
		"capped viewer":                {[]string{"viewer"}, []string{"viewer"}, false},
	} {
		cred := credstore.Credential{ID: "key_1", UserID: uuid.NewString(), OwnerRoles: c.cap, TenantRoles: c.live}
		got, err := (&Handler{}).callerAllowedUnified(context.Background(), uuid.New(), cred, false)
		if err != nil || got != c.want {
			t.Errorf("%s: allowed = %v, %v; want %v", name, got, err, c.want)
		}
	}
}
