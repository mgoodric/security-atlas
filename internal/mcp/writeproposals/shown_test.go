package writeproposals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

type fixedRules struct {
	rules []string
	err   error
}

func (f fixedRules) RedactionRulesFor(context.Context, string, string, string) ([]string, error) {
	return f.rules, f.err
}

func TestShown(t *testing.T) {
	const marked = "zz-marked-7f3a"
	rules := fixedRules{rules: []string{"$.api_key"}}
	input := `{"kind":"k.v1","payload":{"api_key":"` + marked + `","n":1}}`
	for name, tc := range map[string]struct {
		rules          redact.Lookup
		tool, input    string
		withheld, want string
	}{
		"redacted":      {rules, ToolPushEvidence, input, "", redact.Marker},
		"no lookup":     {nil, ToolPushEvidence, input, redact.WithheldNote, `"payload":null`},
		"lookup failed": {fixedRules{err: errors.New("down")}, ToolPushEvidence, input, redact.WithheldNote, `"payload":null`},
		"no kind":       {rules, ToolPushEvidence, `{"payload":{"api_key":"` + marked + `"}}`, redact.WithheldNote, `"payload":null`},
		"not an object": {rules, ToolPushEvidence, `{"kind":"k.v1","payload":"` + marked + `"}`, redact.WithheldNote, `"payload":null`},
		"other name":    {rules, ToolPushEvidence, `{"kind":"k.v1","Payload":{"api_key":"` + marked + `"}}`, "", redact.Marker},
		"not an input":  {rules, ToolPushEvidence, `["` + marked + `"]`, redact.WithheldNote, "null"},
		"other tool":    {rules, ToolUpdateControlState, `{"Payload":{"api_key":"` + marked + `"}}`, redact.WithheldNote, "null"},
	} {
		p := Proposal{ToolName: tc.tool, ToolInput: json.RawMessage(tc.input)}
		got, withheld := NewStore(nil).WithRedaction(tc.rules).Shown(context.Background(), p)
		if withheld != tc.withheld || !strings.Contains(string(got), tc.want) || strings.Contains(string(got), marked) {
			t.Errorf("%s: %s withheld=%q", name, got, withheld)
		}
		if string(p.ToolInput) != tc.input {
			t.Errorf("%s: stored input changed", name)
		}
	}
	p := Proposal{ToolName: ToolCreateRisk, ToolInput: json.RawMessage(`{"title":"t"}`)}
	if got, withheld := NewStore(nil).Shown(context.Background(), p); string(got) != `{"title":"t"}` || withheld != "" {
		t.Errorf("create_risk: %s %q", got, withheld)
	}
}

// The values a review takes from a stored record go through the same rules.
func TestRedactReview(t *testing.T) {
	const marked = "zz-marked-7f3a"
	record := &reviewedRecord{kind: "k.v1", version: "1.0.0", payload: json.RawMessage(`{"rationale":"` + marked + `"}`)}
	for name, tc := range map[string]struct {
		rules           redact.Lookup
		payload, reason string
	}{
		"rule added later": {fixedRules{rules: []string{"$.rationale"}}, redact.Marker, redact.Marker},
		"lookup failed":    {fixedRules{err: errors.New("down")}, redact.WithheldNote, redact.WithheldNote},
		"no lookup":        {nil, redact.WithheldNote, redact.WithheldNote},
	} {
		out := Review{Version: "v", Changes: []Change{{Field: "Rationale", Proposed: marked}, {Field: "Payload", Proposed: marked}}}
		NewStore(nil).WithRedaction(tc.rules).redactReview(context.Background(), Proposal{}, &out, record)
		reason, payload := out.Changes[0].Proposed, out.Changes[1].Proposed
		if (out.Blocked != "") != (tc.payload == redact.WithheldNote) {
			t.Errorf("%s: blocked %q", name, out.Blocked)
		}
		// Confirm refuses a request with no version.
		if (out.Version == "") != (tc.payload == redact.WithheldNote) {
			t.Errorf("%s: version %q", name, out.Version)
		}
		if !strings.Contains(reason, tc.reason) || !strings.Contains(payload, tc.payload) ||
			strings.Contains(reason+payload, marked) {
			t.Errorf("%s: rationale %q payload %q", name, reason, payload)
		}
	}
}

// tool_input is not hashed into a review's version, or a reader could test
// guesses at a redacted value against it.
func TestFinish_VersionLeavesOutToolInput(t *testing.T) {
	id := uuid.New()
	version := func(input string) string {
		d := &describer{p: Proposal{ID: id, ToolName: ToolPushEvidence, ToolInput: json.RawMessage(input)}}
		d.out.Changes = []Change{{Field: "Payload", Proposed: redact.Marker}}
		review, err := d.finish(state{})
		if err != nil || review.Version == "" {
			t.Fatalf("finish: %q %v", review.Version, err)
		}
		return review.Version
	}
	if version(`{"payload":{"api_key":"a"}}`) != version(`{"payload":{"api_key":"b"}}`) {
		t.Error("the version depends on tool_input")
	}
}

type countingRules struct{ calls int }

func (c *countingRules) RedactionRulesFor(context.Context, string, string, string) ([]string, error) {
	c.calls++
	return nil, errors.New("down")
}

func TestRememberingRules_LooksUpEachSchemaOnce(t *testing.T) {
	rules := &countingRules{}
	store := NewStore(nil).WithRedaction(rules)
	view := store.RememberingRules()
	for _, kind := range []string{"a.v1", "a.v1", "b.v1", "a.v1"} {
		p := Proposal{ToolName: ToolPushEvidence, ToolInput: json.RawMessage(`{"kind":"` + kind + `","payload":{"n":1}}`)}
		if _, withheld := view.Shown(context.Background(), p); withheld == "" {
			t.Errorf("%s: not withheld", kind)
		}
	}
	if rules.calls != 2 {
		t.Errorf("lookups = %d, want 2", rules.calls)
	}
	p := Proposal{ToolName: ToolPushEvidence, ToolInput: json.RawMessage(`{"kind":"a.v1","payload":{}}`)}
	store.Shown(context.Background(), p)
	if rules.calls != 3 {
		t.Errorf("the store itself remembered: %d", rules.calls)
	}
}

func TestPushEvidenceRecord_PayloadErrorQuotesNothing(t *testing.T) {
	p := Proposal{ID: uuid.New(), ToolName: ToolPushEvidence, ToolInput: json.RawMessage(
		`{"control_id":"` + uuid.NewString() + `","kind":"k.v1","result":"pass","payload":{"n":7431e999}}`)}
	_, err := pushEvidenceRecord(p)
	if !errors.Is(err, ErrInvalidInput) || strings.Contains(err.Error(), "7431") {
		t.Errorf("err = %v", err)
	}
}
