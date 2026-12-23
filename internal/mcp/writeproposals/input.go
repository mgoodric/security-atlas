// input.go — #3229: the one way a tool_input is read.
//
// encoding/json matches a key to a field case-insensitively, with Unicode
// folding ("ſtate" is State), and the last match wins. An applier reading
// that way writes something other than what a person reading the exact keys
// was shown. So the appliers, their filing checks and the review page all
// decode here, and a key that is unknown, repeated or not exactly a field's
// name is refused.

package writeproposals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
)

// decodeInput decodes tool's tool_input into out, a pointer to that tool's
// input struct. Every refusal is ErrInvalidInput.
func decodeInput(tool string, raw []byte, out any) error {
	keys, err := objectKeys(raw)
	if err != nil {
		return fmt.Errorf("%w: apply %s: parse input: %w", ErrInvalidInput, tool, err)
	}
	fields := jsonNames(out)
	for _, k := range keys {
		if !slices.Contains(fields, k) {
			return fmt.Errorf("%w: apply %s: tool_input has a field this tool does not take: %q", ErrInvalidInput, tool, k)
		}
	}
	if a, b, ok := repeated(keys); ok {
		return fmt.Errorf("%w: apply %s: tool_input names one field twice: %q and %q", ErrInvalidInput, tool, a, b)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: apply %s: parse input: %w", ErrInvalidInput, tool, err)
	}
	return nil
}

// jsonNames is the JSON names of out's struct fields.
func jsonNames(out any) []string {
	t := reflect.TypeOf(out).Elem()
	names := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		names = append(names, name)
	}
	return names
}

// objectKeys is the top-level keys of a JSON object, repeats kept. null has
// none, as it decodes into a struct with nothing set.
func objectKeys(raw []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if open == nil {
		return nil, nil
	}
	if open != json.Delim('{') {
		return nil, errors.New("tool_input must be a JSON object")
	}
	var keys []string
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		keys = append(keys, key.(string))
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return keys, nil
}

// repeated is the first two keys that name one field, folded as
// encoding/json matches names.
func repeated(keys []string) (first, second string, ok bool) {
	for i, k := range keys {
		for _, earlier := range keys[:i] {
			if strings.EqualFold(k, earlier) {
				return earlier, k, true
			}
		}
	}
	return "", "", false
}

// unambiguous refuses two keys of one object that fold together, in a
// nested value an applier reads by name. A value that is not an object is
// left to its own validation.
func unambiguous(tool, field string, raw []byte) error {
	keys, err := objectKeys(raw)
	if err != nil {
		return nil
	}
	if a, b, ok := repeated(keys); ok {
		return fmt.Errorf("%w: apply %s: %s names one field twice: %q and %q", ErrInvalidInput, tool, field, a, b)
	}
	return nil
}

// ignored refuses a field this input sets that the applier would not store.
func ignored(tool, field, why string) error {
	return fmt.Errorf("%w: apply %s: %s is not stored %s; leave it out", ErrInvalidInput, tool, field, why)
}

// oneOwner refuses an owner named both ways: only owner_user_id would be
// stored.
func oneOwner(tool, text, userID string) error {
	if text != "" && userID != "" {
		return ignored(tool, "treatment_owner", "beside owner_user_id")
	}
	return nil
}

// createRiskDecode reads a create_risk tool_input.
func createRiskDecode(raw []byte) (CreateRiskInput, error) {
	var in CreateRiskInput
	if err := decodeInput(ToolCreateRisk, raw, &in); err != nil {
		return in, err
	}
	if err := unambiguous(ToolCreateRisk, "inherent_score", in.InherentScore); err != nil {
		return in, err
	}
	if err := oneOwner(ToolCreateRisk, in.TreatmentOwner, in.OwnerUserID); err != nil {
		return in, err
	}
	if in.Treatment != "accept" || in.AcceptanceStatus != "proposed" {
		const why = "without a proposed acceptance"
		if in.Justification != "" {
			return in, ignored(ToolCreateRisk, "justification", why)
		}
		if in.ProposedUntil != "" {
			return in, ignored(ToolCreateRisk, "proposed_until", why)
		}
	}
	return in, nil
}

// riskTreatmentDecode reads an update_risk_treatment tool_input.
func riskTreatmentDecode(raw []byte) (UpdateRiskTreatmentInput, error) {
	var in UpdateRiskTreatmentInput
	if err := decodeInput(ToolUpdateRiskTreatment, raw, &in); err != nil {
		return in, err
	}
	if err := oneOwner(ToolUpdateRiskTreatment, in.TreatmentOwner, in.OwnerUserID); err != nil {
		return in, err
	}
	if in.Justification != "" && (in.Treatment != "accept" || in.AcceptanceStatus != "proposed") {
		return in, ignored(ToolUpdateRiskTreatment, "justification", "without a proposed acceptance")
	}
	if in.AcceptedUntil != nil && in.Treatment != "accept" {
		return in, ignored(ToolUpdateRiskTreatment, "accepted_until", "unless treatment is accept")
	}
	return in, nil
}
