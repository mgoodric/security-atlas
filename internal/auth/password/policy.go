package password

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Length bounds for a password a person chooses (#3225). The maximum keeps
// an unauthenticated caller from handing argon2id an arbitrarily large input.
const (
	MinLength = 12
	MaxLength = 128
)

// PolicyText states the policy. The web app's set-password form shows the
// same rules.
var PolicyText = fmt.Sprintf(
	"password must be %d to %d characters and must not be your email address",
	MinLength, MaxLength)

// ErrPolicy is returned by CheckPolicy.
var ErrPolicy = errors.New(PolicyText)

// CheckPolicy returns ErrPolicy when plaintext is too short, too long, or
// the email address itself. Length is counted in characters.
func CheckPolicy(plaintext, email string) error {
	n := utf8.RuneCountInString(plaintext)
	if n < MinLength || n > MaxLength || (email != "" && strings.EqualFold(plaintext, email)) {
		return ErrPolicy
	}
	return nil
}
