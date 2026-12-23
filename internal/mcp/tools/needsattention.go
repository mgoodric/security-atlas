// list_needs_attention tool — wraps GET /v1/needs-attention (#3227). The
// items, their order and who may see which view are the platform's.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// needsAttentionMaxLimit is the API's own page maximum.
const needsAttentionMaxLimit = 100

const listNeedsAttentionInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "for": {
      "type": "string",
      "enum": ["me", "all"],
      "description": "\"me\": items you own or must approve. \"all\": every item (admins and GRC leads only). Omit to let the platform choose."
    },
    "type": {
      "type": "string",
      "description": "Comma-separated item types: control, policy, risk, vendor, action_plan, exception, policy_ack, risk_acceptance, framework_scope."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 100,
      "description": "Result cap; default 100, max 100."
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "Items to skip, to read past a capped result."
    }
  }
}`

type listNeedsAttentionArgs struct {
	For    string `json:"for"`
	Type   string `json:"type"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

// ListNeedsAttentionTool wraps GET /v1/needs-attention.
type ListNeedsAttentionTool struct {
	client *mcp.Client
}

// NewListNeedsAttention constructs the tool.
func NewListNeedsAttention(c *mcp.Client) *ListNeedsAttentionTool {
	return &ListNeedsAttentionTool{client: c}
}

// Definition implements mcp.Tool.
func (t *ListNeedsAttentionTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name:        "list_needs_attention",
		Description: "The ranked needs-attention list the dashboard shows: failing controls, controls whose latest evaluation failed or timed out, long-inconclusive controls, owned controls that never had evidence, approvals, policy source problems, overdue and due-soon work and ownership gaps. The \"me\" view holds only your own items; for every failing control use list_controls with state=fail. capped is true when items were left out.",
		InputSchema: json.RawMessage(listNeedsAttentionInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *ListNeedsAttentionTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in listNeedsAttentionArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	switch {
	case in.Limit <= 0:
		in.Limit = needsAttentionMaxLimit
	case in.Limit > needsAttentionMaxLimit:
		return nil, fmt.Errorf("limit %d exceeds max %d", in.Limit, needsAttentionMaxLimit)
	}
	if in.Offset < 0 {
		return nil, fmt.Errorf("offset must be 0 or more")
	}
	q := url.Values{"limit": {strconv.Itoa(in.Limit)}, "offset": {strconv.Itoa(in.Offset)}}
	if in.For != "" {
		q.Set("for", in.For)
	}
	if in.Type != "" {
		q.Set("type", in.Type)
	}
	var resp struct {
		For        string            `json:"for"`
		Items      []json.RawMessage `json:"items"`
		Total      int               `json:"total"`
		Counts     map[string]int    `json:"counts"`
		TypeCounts map[string]int    `json:"type_counts"`
	}
	if err := t.client.Get(ctx, "/v1/needs-attention", q, &resp); err != nil {
		return nil, err
	}
	items := resp.Items
	if items == nil {
		items = []json.RawMessage{}
	}
	return map[string]any{
		"for":         resp.For,
		"items":       items,
		"count":       len(items),
		"total":       resp.Total,
		"counts":      resp.Counts,
		"type_counts": resp.TypeCounts,
		"limit":       in.Limit,
		"offset":      in.Offset,
		"capped":      in.Offset+len(items) < resp.Total,
	}, nil
}
