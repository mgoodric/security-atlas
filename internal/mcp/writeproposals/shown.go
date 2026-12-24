// shown.go — what a reader sees of tool_input.
//
// A push_evidence input carries an evidence payload as it was filed, before
// ingest redacts it. Appliers read the stored input; every response and page
// gets this copy instead.

package writeproposals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

const inputAsFiled = "Input as filed"

// WithRedaction supplies the rules that redact a shown payload. Without it
// every payload is withheld.
func (s *Store) WithRedaction(l redact.Lookup) *Store {
	s.rules = l
	return s
}

// RememberingRules is s for one request that shows many proposals: each
// kind and version is looked up, and a failure logged, once. It is not safe
// for concurrent use.
func (s *Store) RememberingRules() *Store {
	view := *s
	if s.rules != nil {
		view.rules = &rememberedRules{lookup: s.rules, seen: map[[3]string]ruleResult{}}
	}
	return &view
}

type ruleResult struct {
	rules []string
	err   error
}

type rememberedRules struct {
	lookup redact.Lookup
	seen   map[[3]string]ruleResult
}

// errRepeated marks a lookup failure that has been logged.
var errRepeated = errors.New("remembered")

func (r *rememberedRules) RedactionRulesFor(ctx context.Context, tenantID, kind, version string) ([]string, error) {
	key := [3]string{tenantID, kind, version}
	if got, ok := r.seen[key]; ok {
		if got.err != nil {
			return nil, fmt.Errorf("%w: %w", errRepeated, got.err)
		}
		return got.rules, nil
	}
	rules, err := r.lookup.RedactionRulesFor(ctx, tenantID, kind, version)
	r.seen[key] = ruleResult{rules, err}
	return rules, err
}

// Shown is p's tool_input with its payload redacted under the kind's current
// rules. When that cannot be done the payload is null and withheld says why.
// p is not changed.
func (s *Store) Shown(ctx context.Context, p Proposal) (input json.RawMessage, withheld string) {
	if len(p.ToolInput) == 0 {
		return json.RawMessage("{}"), ""
	}
	push := p.ToolName == ToolPushEvidence
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(p.ToolInput, &fields); err != nil || fields == nil {
		if push {
			return json.RawMessage("null"), redact.WithheldNote
		}
		return p.ToolInput, ""
	}
	known := jsonNames(&PushEvidenceInput{})
	changed := false
	for name, value := range fields {
		switch {
		case push && name == "payload":
			if string(value) == "null" {
				continue
			}
			shown, ok := s.redacted(ctx, p, fields, value)
			if !ok {
				shown, withheld = json.RawMessage("null"), redact.WithheldNote
			}
			fields[name], changed = shown, true
		// Rows filed before filing refused unknown fields can hold a
		// payload under another name.
		case push && !slices.Contains(known, name):
			fields[name], changed = json.RawMessage(`"`+redact.Marker+`"`), true
		case !push && strings.EqualFold(name, "payload"):
			fields[name], changed, withheld = json.RawMessage("null"), true, redact.WithheldNote
		}
	}
	if !changed {
		return p.ToolInput, ""
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		return json.RawMessage("null"), redact.WithheldNote
	}
	return bytes.TrimSpace(buf.Bytes()), withheld
}

// redacted is a push_evidence payload under the rules of the kind and
// version its applier would use. Only an object can be checked against them.
func (s *Store) redacted(ctx context.Context, p Proposal, fields map[string]json.RawMessage, payload json.RawMessage) (json.RawMessage, bool) {
	var kind, version string
	_ = json.Unmarshal(fields["kind"], &kind)
	_ = json.Unmarshal(fields["schema_version"], &version)
	if version == "" {
		version = DefaultPushSchemaVersion
	}
	if s.rules == nil || !bytes.HasPrefix(payload, []byte("{")) {
		return nil, false
	}
	out, err := redact.Current(ctx, s.rules, p.TenantID.String(), kind, version, payload)
	if err != nil {
		if !errors.Is(err, errRepeated) {
			slog.WarnContext(ctx, "writeproposals: payload withheld", "proposal_id", p.ID,
				"evidence_kind", kind, "schema_version", version, "error", err.Error())
		}
		return nil, false
	}
	return out, true
}

// reviewedRecord is the schema and payload of the record a review shows.
type reviewedRecord struct {
	kind, version string
	payload       json.RawMessage
}

// redactReview replaces the payload values of a review with what a reader
// may see. The version is left as computed from the stored values, which is
// what confirm compares. A review whose payload is withheld is blocked and
// has no version, so confirm refuses it: nobody approves what they were not
// shown.
func (s *Store) redactReview(ctx context.Context, p Proposal, out *Review, record *reviewedRecord) {
	var shown json.RawMessage
	ok := false
	if record != nil && s.rules != nil && len(record.payload) > 0 {
		b, err := redact.Current(ctx, s.rules, p.TenantID.String(), record.kind, record.version, record.payload)
		if err != nil {
			slog.WarnContext(ctx, "writeproposals: payload withheld", "proposal_id", p.ID,
				"evidence_kind", record.kind, "schema_version", record.version, "error", err.Error())
		}
		shown, ok = b, err == nil
	}
	var payload map[string]json.RawMessage
	if ok {
		_ = json.Unmarshal(shown, &payload)
	}
	changes := out.Changes[:0]
	for _, c := range out.Changes {
		switch c.Field {
		case inputAsFiled:
			input, withheld := s.Shown(ctx, p)
			c.Proposed = visible(jsonText(input))
			if withheld != "" {
				c.Proposed += "\n(" + withheld + ")"
				out.Version = ""
			}
		case "Payload":
			c.Proposed = redact.WithheldNote
			if ok {
				c.Proposed = visible(jsonText(shown))
				if strings.Contains(c.Proposed, redact.Marker) {
					c.Proposed += "\n(Some values are redacted before they are stored.)"
				}
			}
		// The override's rationale is a field of its payload.
		case "Rationale":
			c.Proposed = redact.WithheldNote
			if ok {
				c.Proposed = visible(text(payload["rationale"]))
			}
		}
		if !ok && (c.Field == "Payload" || c.Field == "Rationale") {
			out.Version = ""
			if out.Blocked == "" {
				out.Blocked = redact.WithheldNote
			}
		}
		changes = append(changes, c)
	}
	out.Changes = changes
}
