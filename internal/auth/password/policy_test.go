package password_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/auth/password"
)

func TestCheckPolicy(t *testing.T) {
	t.Parallel()
	email := "new.person@example.test"
	for name, tc := range map[string]struct {
		in string
		ok bool
	}{
		"empty":              {"", false},
		"one short":          {strings.Repeat("a", password.MinLength-1), false},
		"at minimum":         {strings.Repeat("a", password.MinLength), true},
		"at maximum":         {strings.Repeat("a", password.MaxLength), true},
		"one long":           {strings.Repeat("a", password.MaxLength+1), false},
		"multibyte counted":  {strings.Repeat("é", password.MinLength), true},
		"email":              {email, false},
		"email case variant": {strings.ToUpper(email), false},
	} {
		err := password.CheckPolicy(tc.in, email)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
		}
		if !tc.ok && !errors.Is(err, password.ErrPolicy) {
			t.Errorf("%s: got %v, want ErrPolicy", name, err)
		}
	}
}
