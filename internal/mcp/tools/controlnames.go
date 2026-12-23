package tools

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// ownControlIDs maps a control's UUID to the organisation's own ID, for the
// tools whose platform rows carry only the UUID (#3344). A control with no
// own ID is absent. A failed read yields an empty map: the rows are still
// the answer, only without the names.
func ownControlIDs(ctx context.Context, c *mcp.Client) map[string]string {
	var resp struct {
		Controls []struct {
			ID           string `json:"id"`
			OrgControlID string `json:"org_control_id"`
		} `json:"controls"`
	}
	out := map[string]string{}
	if err := c.Get(ctx, "/v1/controls/names", url.Values{}, &resp); err != nil {
		return out
	}
	for _, n := range resp.Controls {
		if n.OrgControlID != "" {
			out[n.ID] = n.OrgControlID
		}
	}
	return out
}

// withOwnControlID adds org_control_id to each row whose control_id names a
// control with an own ID. Every other row is returned byte for byte.
func withOwnControlID(ctx context.Context, c *mcp.Client, rows []json.RawMessage) []json.RawMessage {
	if len(rows) == 0 {
		return rows
	}
	ids := ownControlIDs(ctx, c)
	if len(ids) == 0 {
		return rows
	}
	for i, raw := range rows {
		var row map[string]json.RawMessage
		if json.Unmarshal(raw, &row) != nil {
			continue
		}
		var controlID string
		if json.Unmarshal(row["control_id"], &controlID) != nil || ids[controlID] == "" {
			continue
		}
		row["org_control_id"], _ = json.Marshal(ids[controlID])
		if merged, err := json.Marshal(row); err == nil {
			rows[i] = merged
		}
	}
	return rows
}

// nameLinkedControls fills each risk's linked_control_org_ids.
func nameLinkedControls(ctx context.Context, c *mcp.Client, risks []riskRow) {
	linked := false
	for _, r := range risks {
		linked = linked || len(r.LinkedControlIDs) > 0
	}
	if !linked {
		return
	}
	ids := ownControlIDs(ctx, c)
	for i := range risks {
		for _, id := range risks[i].LinkedControlIDs {
			if ids[id] == "" {
				continue
			}
			if risks[i].LinkedControlOrgIDs == nil {
				risks[i].LinkedControlOrgIDs = map[string]string{}
			}
			risks[i].LinkedControlOrgIDs[id] = ids[id]
		}
	}
}
