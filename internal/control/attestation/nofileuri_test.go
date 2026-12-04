package attestation

import (
	"strings"
	"testing"
)

// #3135: a schema rejection must not carry a file:// URI or the server cwd.
func TestValidateAttestationDataErrorHasNoFileURI(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"type": "object", "required": []any{"reviewer"}}
	err := ValidateAttestationData(schema, map[string]any{})
	if err == nil {
		t.Fatal("expected a validation error")
	}
	if strings.Contains(err.Error(), "file://") {
		t.Errorf("error leaks a file URI: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "reviewer") {
		t.Errorf("error lost the field name: %q", err.Error())
	}
}
