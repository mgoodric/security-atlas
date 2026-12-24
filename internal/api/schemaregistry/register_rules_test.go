package schemaregistry

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

// Registration refuses rules the redactor cannot apply, before any write.
func TestRegisterRefusesMalformedRedactionRules(t *testing.T) {
	t.Parallel()
	for name, rules := range map[string]string{
		"no prefix":     `["note"]`,
		"index":         `["$.items[0]"]`,
		"not an array":  `"$.note"`,
		"not a string":  `[1]`,
		"null element":  `[null]`,
		"empty segment": `["$.a..b"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A nil pool: a request that passed the check would panic.
			_, err := NewService(nil).Register(context.Background(), RegisterRequest{
				TenantID: uuid.NewString(), Kind: "example.rules", Semver: "1.0.0",
				SchemaJSON: []byte(`{"type":"object","x-redaction-rules":` + rules + `}`),
				Owner:      "test", IsAdmin: true, HasCredential: true,
			})
			if !errors.Is(err, redact.ErrMalformedRule) {
				t.Fatalf("err = %v, want ErrMalformedRule", err)
			}
		})
	}
}
