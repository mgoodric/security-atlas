package apikeystore

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/api/credstore"
)

// #2384: an issue or rotate audit row names the key by its label, and an
// unlabelled key's row carries no label field.
func TestKeyAuditOf_Label(t *testing.T) {
	t.Parallel()
	labelled, err := json.Marshal(keyAuditOf(credstore.Credential{ID: "key_x", Label: "CI deploy"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(labelled), `"label":"CI deploy"`) {
		t.Errorf("labelled key audit = %s, want label", labelled)
	}
	plain, err := json.Marshal(keyAuditOf(credstore.Credential{ID: "key_y"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), `"label"`) {
		t.Errorf("unlabelled key audit = %s, want no label", plain)
	}
}

// An audit row names the owning user's id when a user owns the key, and has
// no owner field otherwise.
func TestKeyAuditOf_OwnerUserID(t *testing.T) {
	t.Parallel()
	const id = "11111111-1111-1111-1111-111111111111"
	for _, c := range []struct {
		name string
		cred credstore.Credential
		want string
	}{
		{"user-owned", credstore.Credential{ID: "key_x", UserID: id}, id},
		{"user subject", credstore.Credential{ID: "key_x", UserID: "user:" + id}, id},
		{"unbound", credstore.Credential{ID: "key_x", UserID: "key_x"}, ""},
		{"not a user", credstore.Credential{ID: "key_x", UserID: "bootstrap-admin"}, ""},
	} {
		raw, err := json.Marshal(keyAuditOf(c.cred))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		owner, present := got["owner_user_id"]
		if c.want == "" && present {
			t.Errorf("%s: audit = %s, want no owner_user_id", c.name, raw)
		}
		if c.want != "" && owner != c.want {
			t.Errorf("%s: audit = %s, want owner_user_id %s", c.name, raw, c.want)
		}
	}
}
