package invites

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestParseToken(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	id, secret, err := ParseToken(tenant.String() + ".abc")
	if err != nil || id != tenant || secret != "abc" {
		t.Fatalf("ParseToken(valid) = %v %q %v", id, secret, err)
	}
	for name, token := range map[string]string{
		"empty":       "",
		"no dot":      "abc",
		"no secret":   tenant.String() + ".",
		"long secret": tenant.String() + "." + strings.Repeat("a", 129),
		"bad tenant":  "not-a-uuid.abc",
		"nil tenant":  uuid.Nil.String() + ".abc",
	} {
		if _, _, err := ParseToken(token); !errors.Is(err, ErrInvalidLink) {
			t.Errorf("%s: err = %v, want ErrInvalidLink", name, err)
		}
	}
}

func TestNewInputValidate(t *testing.T) {
	t.Parallel()
	good := NewInput{Email: " a@example.invalid ", DisplayName: " A ", Role: " viewer "}
	got, err := good.Validate()
	if err != nil || got != (NewInput{Email: "a@example.invalid", DisplayName: "A", Role: "viewer"}) {
		t.Fatalf("Validate(valid) = %+v, %v", got, err)
	}
	for name, in := range map[string]NewInput{
		"no name":      {Email: "a@example.invalid", Role: "viewer"},
		"long name":    {Email: "a@example.invalid", DisplayName: strings.Repeat("n", 201), Role: "viewer"},
		"no email":     {DisplayName: "A", Role: "viewer"},
		"named email":  {Email: "A <a@example.invalid>", DisplayName: "A", Role: "viewer"},
		"long email":   {Email: strings.Repeat("a", 250) + "@example.invalid", DisplayName: "A", Role: "viewer"},
		"unknown role": {Email: "a@example.invalid", DisplayName: "A", Role: "owner"},
		"super admin":  {Email: "a@example.invalid", DisplayName: "A", Role: "super_admin"},
	} {
		if _, err := in.Validate(); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
}

func TestSecrets(t *testing.T) {
	t.Parallel()
	a, err := newSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newSecret()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || len(a) != 43 {
		t.Fatalf("secrets = %q, %q", a, b)
	}
	if len(hashSecret(a)) != 32 {
		t.Fatal("hash is not sha256")
	}
}
