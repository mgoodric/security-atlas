// list_controls / get_control tools — wrap GET /v1/controls?include=state
// and GET /v1/controls/{id}/state?include=explanation (#3227). Slice 172
// AC-6 + AC-7.
//
// Both read the tenant's own controls. State, freshness, owner and the
// explanation come from the platform; the tools compute none of it, so they
// cannot disagree with the web UI and cannot show a caller more than the
// API would.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// ===== list_controls =====

const listControlsInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "state": {
      "type": "string",
      "enum": ["pass", "fail", "inconclusive", "excepted", "na"],
      "description": "Keep controls in this current state (worst across scope cells). Use \"fail\" for what is failing. A never-evaluated control has no state and matches no value."
    },
    "freshness": {
      "type": "string",
      "enum": ["fresh", "stale", "no_evidence"],
      "description": "Keep controls with this evidence freshness: \"stale\" (the newest evidence is too old) or \"no_evidence\". A never-evaluated control has no freshness and matches no value."
    },
    "framework_id": {
      "type": "string",
      "description": "Framework filter (NOT YET SUPPORTED — passing this returns a tool error). Each row lists its mapped frameworks."
    },
    "scope": {
      "type": "string",
      "description": "Scope cell filter (NOT YET SUPPORTED — passing this returns a tool error)."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 500,
      "description": "Result cap; default 100, max 500."
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "Rows to skip, to read past a capped result."
    }
  }
}`

type listControlsArgs struct {
	State       string `json:"state"`
	Freshness   string `json:"freshness"`
	FrameworkID string `json:"framework_id"`
	Scope       string `json:"scope"`
	Limit       int    `json:"limit"`
	Offset      int    `json:"offset"`
}

// ListControlsTool wraps GET /v1/controls?include=state.
type ListControlsTool struct {
	client *mcp.Client
}

// NewListControls constructs the tool.
func NewListControls(c *mcp.Client) *ListControlsTool { return &ListControlsTool{client: c} }

// Definition implements mcp.Tool.
func (t *ListControlsTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name:        "list_controls",
		Description: "List the tenant's active controls with current state (result), evidence freshness, when last evaluated, owner and mapped frameworks, failing first. Filter by state and freshness. total counts every match; capped is true when rows were left out (page with offset).",
		InputSchema: json.RawMessage(listControlsInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *ListControlsTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in listControlsArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	if in.FrameworkID != "" {
		return nil, fmt.Errorf("framework_id filter not yet supported: each row lists its mapped frameworks; filter on that")
	}
	if in.Scope != "" {
		return nil, fmt.Errorf("scope filter not yet supported")
	}
	limit, err := clampLimit(in.Limit)
	if err != nil {
		return nil, err
	}
	if in.Offset < 0 {
		return nil, fmt.Errorf("offset must be 0 or more")
	}

	q := url.Values{
		"include": {"state"},
		"limit":   {strconv.Itoa(limit)},
		"offset":  {strconv.Itoa(in.Offset)},
	}
	if in.State != "" {
		q.Set("result", in.State)
	}
	if in.Freshness != "" {
		q.Set("freshness", in.Freshness)
	}
	var resp struct {
		Controls []controlRow `json:"controls"`
		Total    int          `json:"total"`
	}
	if err := t.client.Get(ctx, "/v1/controls", q, &resp); err != nil {
		return nil, err
	}
	out := resp.Controls
	if out == nil {
		out = []controlRow{}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	total := max(resp.Total, len(out))
	return map[string]any{
		"controls": out,
		"count":    len(out),
		"total":    total,
		"limit":    limit,
		"offset":   in.Offset,
		"capped":   in.Offset+len(out) < total,
	}, nil
}

// controlRow mirrors the /v1/controls?include=state row. Field names match
// the platform's wire shape (P0-A2).
type controlRow struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	ControlFamily  string `json:"control_family"`
	SCFID          string `json:"scf_id"`
	LifecycleState string `json:"lifecycle_state"`
	BundleID       string `json:"bundle_id"`
	// OrgControlID is the organisation's own ID, "" when it has none.
	OrgControlID string `json:"org_control_id"`
	// State is null for a control never evaluated.
	State *controlState `json:"state"`
	// EvaluationFailure is present while the latest evaluation failed or
	// timed out; State is then the last good one.
	EvaluationFailure json.RawMessage `json:"evaluation_failure,omitempty"`
	Frameworks        []string        `json:"frameworks"`
	// OwnerUserID is null when nobody is assigned.
	OwnerUserID *string `json:"owner_user_id"`
	OwnerName   string  `json:"owner_name,omitempty"`
}

type controlState struct {
	Result          string  `json:"result"`
	FreshnessStatus string  `json:"freshness_status"`
	LastObservedAt  *string `json:"last_observed_at"`
	EvaluatedAt     string  `json:"evaluated_at"`
}

// ===== get_control =====

const getControlInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["anchor_id"],
  "properties": {
    "anchor_id": {
      "type": "string",
      "description": "The control, named by its SCF code (e.g., \"IAC-37\"), the organisation's own control ID, its bundle ID or its internal UUID. A value that names no control, or more than one, is an error. Required."
    }
  }
}`

type getControlArgs struct {
	AnchorID string `json:"anchor_id"`
}

// GetControlTool reads one control and why it is in its current state.
type GetControlTool struct {
	client *mcp.Client
}

// NewGetControl constructs the tool.
func NewGetControl(c *mcp.Client) *GetControlTool { return &GetControlTool{client: c} }

// Definition implements mcp.Tool.
func (t *GetControlTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name:        "get_control",
		Description: "Fetch one control by SCF code, organisation control ID, bundle ID or UUID, and explain its current state: per scope cell states, each evidence query's outcome, evidence kinds that are missing, the last evidence date when all of it is too old, and the evidence records used (failures first). records_withheld is true when your role does not read evidence. The stored state wins over recomputed_result. They can differ because an exception is active (state excepted; see list_exceptions), the control bundle changed since it was evaluated, or a record was committed late. A query with result error could not be evaluated or ran out of time. When unevaluable is true and freshness_status is empty, nothing was loaded and the counts are unknown. Never returns evidence payloads.",
		InputSchema: json.RawMessage(getControlInputSchema),
	}
}

// ambiguousLimit bounds the candidates an ambiguous name lists.
const ambiguousLimit = 20

// Handle implements mcp.Tool.
func (t *GetControlTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in getControlArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	ref := strings.TrimSpace(in.AnchorID)
	if ref == "" {
		return nil, fmt.Errorf("anchor_id is required")
	}
	var list struct {
		Controls []controlRow `json:"controls"`
		Total    int          `json:"total"`
	}
	q := url.Values{"include": {"state"}, "ref": {ref}, "limit": {strconv.Itoa(ambiguousLimit)}}
	if err := t.client.Get(ctx, "/v1/controls", q, &list); err != nil {
		return nil, err
	}
	switch {
	case len(list.Controls) == 0:
		return nil, fmt.Errorf("control not found: no active control has the SCF code, organisation control ID, bundle ID or UUID %q", ref)
	case len(list.Controls) > 1:
		// UUIDs only: titles and bundle IDs are tenant-written text,
		// which does not belong in error prose.
		ids := make([]string, len(list.Controls))
		for i, c := range list.Controls {
			ids[i] = c.ID
		}
		total := max(list.Total, len(list.Controls))
		return nil, fmt.Errorf("ambiguous control %q: %d controls match; call again with one UUID (the result shows its title): %s", ref, total, strings.Join(ids, ", "))
	}
	control := list.Controls[0]

	// The state read passes through as the platform sends it.
	var state struct {
		States      json.RawMessage `json:"states"`
		Failure     json.RawMessage `json:"evaluation_failure"`
		Explanation json.RawMessage `json:"explanation"`
	}
	path := "/v1/controls/" + url.PathEscape(control.ID) + "/state"
	if err := t.client.Get(ctx, path, url.Values{"include": {"explanation"}}, &state); err != nil {
		return nil, err
	}
	// The control row carries the failure; the state read is the newer one.
	if state.Failure != nil {
		control.EvaluationFailure = state.Failure
	}
	return map[string]any{
		"control":     control,
		"states":      state.States,
		"explanation": state.Explanation,
	}, nil
}
