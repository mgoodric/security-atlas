// Program-record read tools — list_policies / list_vendors /
// list_exceptions / list_action_plans / list_framework_posture. These
// widen the slice-172 read surface (controls, risks, evidence, audit
// periods) to the rest of the program records a security team asks
// about.
//
// Each wraps an existing platform list endpoint whose wire shape is a
// flat `{"<key>": [...]}` object. Rather than re-declare a typed row
// per domain (which would silently drop fields if the platform shape
// evolves — P0-A2), these tools pass the platform rows through verbatim
// as json.RawMessage and only enforce the shared list cap. The output
// shape mirrors the existing read tools: `{"<key>": [...], "count",
// "limit", "capped"}`.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// programListInputSchema is shared by every program-record list tool:
// a single optional `limit` (default 100, max 500 — P0-A9, no
// "give me all" footgun).
const programListInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 500,
      "description": "Result cap; default 100, max 500. A request over 500 is a tool error."
    }
  }
}`

type programListArgs struct {
	Limit int `json:"limit"`
}

// programListTool is a generic read tool over a platform list endpoint
// that returns `{"<listKey>": [...]}`. Constructed via the New* helpers
// below so each registered tool carries its own name/description.
type programListTool struct {
	client   *mcp.Client
	name     string
	desc     string
	endpoint string
	listKey  string
	// annotate, when set, adds to the capped rows before they are returned.
	annotate func(context.Context, *mcp.Client, []json.RawMessage) ([]json.RawMessage, error)
}

// Definition implements mcp.Tool.
func (t *programListTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name:        t.name,
		Description: t.desc,
		InputSchema: json.RawMessage(programListInputSchema),
	}
}

// Handle implements mcp.Tool. It GETs the endpoint, decodes only the
// list under listKey (leaving each row as raw platform JSON), caps it,
// and returns the canonical envelope.
func (t *programListTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in programListArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	limit, err := clampLimit(in.Limit)
	if err != nil {
		return nil, err
	}

	var resp map[string]json.RawMessage
	if err := t.client.Get(ctx, t.endpoint, url.Values{}, &resp); err != nil {
		return nil, err
	}

	rows := []json.RawMessage{}
	if raw, ok := resp[t.listKey]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, fmt.Errorf("decode %q from %s: %w", t.listKey, t.endpoint, err)
		}
	}

	capped := false
	if len(rows) > limit {
		rows = rows[:limit]
		capped = true
	}
	var annotateErr error
	if t.annotate != nil {
		rows, annotateErr = t.annotate(ctx, t.client, rows)
	}

	out := map[string]any{
		t.listKey: rows,
		"count":   len(rows),
		"limit":   limit,
		"capped":  capped,
	}
	if annotateErr != nil {
		out[ownIDsMissingKey] = ownIDsMissingNote
	}
	return out, nil
}

// NewListPolicies wraps GET /v1/policies.
func NewListPolicies(c *mcp.Client) mcp.Tool {
	return &programListTool{
		client:   c,
		name:     "list_policies",
		desc:     "List the bearer tenant's policies (the policy library with acknowledgment state). Returns canonical policy rows.",
		endpoint: "/v1/policies",
		listKey:  "policies",
		annotate: withLinkedControlOrgIDs,
	}
}

// NewListVendors wraps GET /v1/vendors.
func NewListVendors(c *mcp.Client) mcp.Tool {
	return &programListTool{
		client:   c,
		name:     "list_vendors",
		desc:     "List the bearer tenant's third-party vendors (the vendor register with review cadence). Returns canonical vendor rows.",
		endpoint: "/v1/vendors",
		listKey:  "vendors",
	}
}

// NewListExceptions wraps GET /v1/exceptions.
func NewListExceptions(c *mcp.Client) mcp.Tool {
	return &programListTool{
		client:   c,
		name:     "list_exceptions",
		desc:     "List the bearer tenant's exceptions (accepted non-compliance with compensating controls and an expiry). Returns canonical exception rows.",
		endpoint: "/v1/exceptions",
		listKey:  "exceptions",
		annotate: withOwnControlID,
	}
}

// NewListActionPlans wraps GET /v1/action-plans.
func NewListActionPlans(c *mcp.Client) mcp.Tool {
	return &programListTool{
		client:   c,
		name:     "list_action_plans",
		desc:     "List the bearer tenant's action plans (forward-looking remediation commitments with milestones; OSCAL POA&M). Returns canonical action-plan rows.",
		endpoint: "/v1/action-plans",
		listKey:  "action_plans",
	}
}

// NewListFrameworkPosture wraps GET /v1/frameworks/posture. The
// endpoint's wire shape is `{"frameworks": [...], "count": N}` — a flat
// list of per-framework-version posture rows (coverage_pct,
// covered_by_exception_pct, freshness_composite, trend_delta_90d), so the
// generic passthrough
// fits; the sibling `count` is derived and re-emitted by the envelope.
// A row with `scope_set: false` (#2114) has no activated framework scope
// and null percentages; the passthrough carries that as-is.
func NewListFrameworkPosture(c *mcp.Client) mcp.Tool {
	return &programListTool{
		client:   c,
		name:     "list_framework_posture",
		desc:     "List the bearer tenant's per-framework posture (coverage percentage, the share of requirements covered only by exception, freshness composite, and 90-day trend delta — one row per active framework version; excepted controls count as covered and are never a pass). A version with no activated framework scope has scope_set=false and null percentages: its scope is not set, so there is no coverage figure to report. Returns canonical posture rows.",
		endpoint: "/v1/frameworks/posture",
		listKey:  "frameworks",
	}
}
