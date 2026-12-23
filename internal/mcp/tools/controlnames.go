package tools

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// ownIDsMissingKey marks a tool result whose own-control-ID lookup failed,
// so the absence of an own ID is not read as the control having none.
const (
	ownIDsMissingKey  = "own_control_ids_missing"
	ownIDsMissingNote = "The organisation's own control IDs could not be read, so this result does not show them."
)

// ownControlIDs maps a control's UUID to the organisation's own ID, for the
// tools whose platform rows carry only the UUID (#3344). A control with no
// own ID is absent.
func ownControlIDs(ctx context.Context, c *mcp.Client) (map[string]string, error) {
	var resp struct {
		Controls []struct {
			ID           string `json:"id"`
			OrgControlID string `json:"org_control_id"`
		} `json:"controls"`
	}
	if err := c.Get(ctx, "/v1/controls/names", url.Values{}, &resp); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(resp.Controls))
	for _, n := range resp.Controls {
		out[n.ID] = n.OrgControlID
	}
	return out, nil
}

// withOwnControlID adds org_control_id to each row whose control_id names a
// control with an own ID. Every other row is returned byte for byte. A failed
// lookup returns the rows as they were, with the error.
func withOwnControlID(ctx context.Context, c *mcp.Client, rows []json.RawMessage) ([]json.RawMessage, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	ids, err := ownControlIDs(ctx, c)
	if err != nil {
		return rows, err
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
	return rows, nil
}

// withLinkedControlOrgIDs adds linked_control_org_ids to each row whose
// linked_control_ids name controls with own IDs, the same field risk rows
// carry.
func withLinkedControlOrgIDs(ctx context.Context, c *mcp.Client, rows []json.RawMessage) ([]json.RawMessage, error) {
	parsed := make([]map[string]json.RawMessage, len(rows))
	linked := make([][]string, len(rows))
	hasLinks := false
	for i, raw := range rows {
		if json.Unmarshal(raw, &parsed[i]) != nil || json.Unmarshal(parsed[i]["linked_control_ids"], &linked[i]) != nil {
			continue
		}
		hasLinks = hasLinks || len(linked[i]) > 0
	}
	if !hasLinks {
		return rows, nil
	}
	ids, err := ownControlIDs(ctx, c)
	if err != nil {
		return rows, err
	}
	for i := range rows {
		own := ownIDsOf(linked[i], ids)
		if own == nil {
			continue
		}
		parsed[i]["linked_control_org_ids"], _ = json.Marshal(own)
		if merged, err := json.Marshal(parsed[i]); err == nil {
			rows[i] = merged
		}
	}
	return rows, nil
}

// ownIDsOf is the subset of ids that covers linked, or nil when it covers none.
func ownIDsOf(linked []string, ids map[string]string) map[string]string {
	var out map[string]string
	for _, id := range linked {
		if ids[id] == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[id] = ids[id]
	}
	return out
}

// nameLinkedControls fills each risk's linked_control_org_ids.
func nameLinkedControls(ctx context.Context, c *mcp.Client, risks []riskRow) error {
	linked := false
	for _, r := range risks {
		linked = linked || len(r.LinkedControlIDs) > 0
	}
	if !linked {
		return nil
	}
	ids, err := ownControlIDs(ctx, c)
	if err != nil {
		return err
	}
	for i := range risks {
		risks[i].LinkedControlOrgIDs = ownIDsOf(risks[i].LinkedControlIDs, ids)
	}
	return nil
}
