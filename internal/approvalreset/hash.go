// An approval names the content it covers. The approve routes take a hash of
// what the approver was shown and compare it, under the row lock, with the
// hash of what is stored.
package approvalreset

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ErrContentChanged refuses an approval whose content hash is missing or does
// not match the stored content.
var ErrContentChanged = errors.New("the content changed since it was loaded, or content_hash is missing; reload, review it and approve again")

// Hash returns the hex SHA-256 of parts' JSON encoding.
func Hash(parts ...any) string {
	b, err := json.Marshal(parts)
	if err != nil {
		// Unreachable for the plain values hashed here; an empty hash never
		// matches, so approval fails closed.
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// JSONValue decodes stored jsonb so that its key order and spacing do not
// reach the hash. Undecodable bytes are hashed as they are.
func JSONValue(raw []byte) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	return v
}

// AnswerHash covers what an approver of a questionnaire answer sees: value,
// narrative, citations and model provenance.
func AnswerHash(r dbx.QuestionnaireAnswer) string {
	return Hash("questionnaire_answer", r.ID.Bytes, r.AnswerValue, r.Narrative, JSONValue(r.Citations),
		r.PromptVersion, r.ModelName, r.ModelVersion, r.ModelProvider)
}
