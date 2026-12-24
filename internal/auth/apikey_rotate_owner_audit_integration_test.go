//go:build integration

package auth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
)

// The rotate audit row names the owning user of each key, and has no
// owner_user_id for a key no user owns.
func TestAPIKeyAudit_RotateRowNamesTheOwner(t *testing.T) {
	owner := uuid.New()
	for name, issuedBy := range map[string]*uuid.UUID{"user-owned": &owner, "unowned": nil} {
		t.Run(name, func(t *testing.T) {
			tenant, admin := uuid.New(), uuid.New()
			cleanupKeys(t, tenant)
			ctx := withTenant(t, tenant)
			store := newAuditKeyStore()
			by := apikeystore.Actor{UserID: admin, Principal: admin.String()}

			pred, _, err := store.Issue(ctx, tenant.String(), apikeystore.IssueInput{TTL: time.Hour, IssuedBy: issuedBy}, by)
			if err != nil {
				t.Fatalf("issue: %v", err)
			}
			if _, _, _, err := store.Rotate(ctx, tenant.String(), uuid.MustParse(strings.TrimPrefix(pred.ID, "key_")), by); err != nil {
				t.Fatalf("rotate: %v", err)
			}
			rows := keyAuditRows(t, tenant)
			if len(rows) != 2 || rows[1].Action != apikeystore.AuditActionKeyRotate {
				t.Fatalf("audit rows = %d, want issue then rotate", len(rows))
			}
			for side, key := range map[string]map[string]any{
				"before.predecessor": sub(t, rows[1].Before, "predecessor"),
				"after.predecessor":  sub(t, rows[1].After, "predecessor"),
				"after.successor":    sub(t, rows[1].After, "successor"),
			} {
				got, present := key["owner_user_id"]
				switch {
				case issuedBy == nil && present:
					t.Errorf("%s owner_user_id = %v, want none", side, got)
				case issuedBy != nil && got != owner.String():
					t.Errorf("%s owner_user_id = %v, want %s", side, got, owner)
				}
			}
		})
	}
}
