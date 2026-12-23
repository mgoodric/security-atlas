// Slice 173: MCP write tools + HITL approval flow.
//
// Five new tools join the slice-172 read surface:
//
//   - create_risk           — propose a new risk register entry
//   - update_control_state  — propose a control-state override (synthesised
//                             as an evidence record per invariant #2)
//   - push_evidence         — propose an evidence record append
//   - update_risk_treatment — propose a risk treatment + owner change
//   - link_child_risks      — propose attaching risks under an existing
//                             parent risk (#1748)
//   - unlink_child_risk     — propose detaching a child risk (#1748)
//   - confirm_write         — operator-driven approval of a pending proposal
//
// Each write tool dispatches to POST /v1/mcp/write-proposals; the platform
// stores the proposal at state=ai_proposed with ai_assisted=true and
// human_approved=false. A separate confirm_write tool (or the web-UI
// approval button) flips the proposal to state=applied; the platform
// runs the canonical Applier and records human_approver in the same
// transaction.
//
// All four write tools share the AI model name + version as constants so
// the per-tool input schema can omit them; the LLM never picks the model
// it claims to be. Operators wanting a different model run a different
// MCP-server build (slice 182 will land the per-tenant override path).
//
// User-Agent on outbound write requests is `(mcp; ai_assisted=write)`
// per slice 173 — the read-tool User-Agent stays `(mcp; ai_assisted=
// read-only)`. Platform-side audit aggregators distinguish the two.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/mcp"
)

// Default AI provenance — replaced at process start by atlas-mcp's
// build env. Keeping defaults here lets unit tests pass without an
// env var fixture.
const (
	DefaultAIModelName    = "atlas-mcp-client"
	DefaultAIModelVersion = "dev"
)

// AIModelName + AIModelVersion are mutable package-level vars so the
// atlas-mcp main can set the active model identity at process start.
// They are read inside each write tool's Handle() so a runtime override
// (e.g., set via cmd/atlas-mcp/main.go from an env var) takes effect
// without re-constructing the tool slice.
var (
	AIModelName    = DefaultAIModelName
	AIModelVersion = DefaultAIModelVersion
)

// proposalCreateReq mirrors the api/mcpwriteproposals createReq wire
// shape. Kept in this package so the write tool can construct it
// without importing the api/* tree (the api/* tree imports this tree —
// a back-import would cycle).
type proposalCreateReq struct {
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	AIModelName    string          `json:"ai_model_name"`
	AIModelVersion string          `json:"ai_model_version"`
}

// proposalEnvelope is the response shape both POST and GET return.
type proposalEnvelope struct {
	Proposal map[string]any `json:"proposal"`
}

// ===== create_risk =====

const createRiskInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["title", "category"],
  "properties": {
    "title": {
      "type": "string",
      "minLength": 1,
      "maxLength": 200,
      "description": "Short risk title."
    },
    "description": {
      "type": "string",
      "maxLength": 4000,
      "description": "Free-text risk narrative."
    },
    "category": {
      "type": "string",
      "minLength": 1,
      "description": "One of the organisation's own risk categories, by slug or by display name (case-insensitive). Call list_risk_categories for the valid values; archived categories cannot be given to a new risk. An unknown category is refused with the list of valid slugs."
    },
    "methodology": {
      "type": "string",
      "description": "Optional; defaults to nist_800_30. Other valid values: qualitative_5x5, fair."
    },
    "inherent_score": {
      "type": "object",
      "description": "Optional methodology-shaped scoring envelope; structure depends on methodology. Omit it to file an unscored risk, as the app's Score later does."
    },
    "treatment": {
      "type": "string",
      "enum": ["untreated", "avoid", "accept", "transfer", "mitigate"],
      "description": "Optional; defaults to untreated (no treatment decision yet). accept needs acceptance_status=proposed here, since create_risk sets no accepter or expiry; mitigate needs a linked control or action plan, which a new risk does not have."
    },
    "acceptance_status": {
      "type": "string",
      "enum": ["proposed"],
      "description": "Required with treatment=accept, forbidden otherwise. proposed = acceptance pending sign-off; needs justification and proposed_until. A risk cannot be created already approved; approve the acceptance afterwards."
    },
    "justification": {
      "type": "string",
      "description": "Required with acceptance_status=proposed, forbidden otherwise: why the risk should be accepted."
    },
    "proposed_until": {
      "type": "string",
      "description": "Required with acceptance_status=proposed, forbidden otherwise: the proposed expiry, YYYY-MM-DD, after today. The approver sets the approved expiry."
    },
    "treatment_owner": {
      "type": "string",
      "description": "Free text naming who is responsible for the treatment plan, shown as Owner (unlinked) only while no owner_user_id is set. Prefer owner_user_id."
    },
    "owner_user_id": {
      "type": "string",
      "description": "Optional; the risk's owner, the UUID of an active user of this organisation. Do not set treatment_owner with it: the pair is refused. A user of another organisation, a disabled user or an unknown id is refused."
    }
  }
}`

// CreateRiskTool files a create_risk proposal. The proposal sits at
// state=ai_proposed until a tenant admin invokes confirm_write or the
// operator clicks Approve in the UI.
type CreateRiskTool struct {
	client *mcp.Client
}

// NewCreateRisk constructs the tool.
func NewCreateRisk(c *mcp.Client) *CreateRiskTool { return &CreateRiskTool{client: c} }

// Definition implements mcp.Tool.
func (t *CreateRiskTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "create_risk",
		Description: "Propose a new risk register entry. The proposal is staged at " +
			"state='ai_proposed' until a tenant admin confirms or rejects it. " +
			"Use confirm_write(proposal_id) to commit. No audit-binding artifact is " +
			"published until a human approves.",
		InputSchema: json.RawMessage(createRiskInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *CreateRiskTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "create_risk", args)
}

// ===== update_control_state =====

const updateControlStateInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["control_id", "state"],
  "properties": {
    "control_id": {
      "type": "string",
      "description": "Control UUID to override."
    },
    "state": {
      "type": "string",
      "enum": ["pass", "fail", "na", "inconclusive"],
      "description": "Proposed override state."
    },
    "rationale": {
      "type": "string",
      "maxLength": 4000,
      "description": "Why this override is needed; required by the operator before confirm."
    }
  }
}`

// UpdateControlStateTool files an update_control_state proposal.
type UpdateControlStateTool struct {
	client *mcp.Client
}

// NewUpdateControlState constructs the tool.
func NewUpdateControlState(c *mcp.Client) *UpdateControlStateTool {
	return &UpdateControlStateTool{client: c}
}

// Definition implements mcp.Tool.
func (t *UpdateControlStateTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "update_control_state",
		Description: "Propose a control-state override (manual.control_state_override.v1 " +
			"evidence record). Constitutional invariant #2 forbids direct writes to " +
			"control_evaluations; this tool routes through evidence so the eval engine " +
			"observes the override on the same pipeline as connector-pushed evidence. " +
			"Approval records the override; it does not set the control's state, which " +
			"is recalculated from all evidence and may not change. " +
			"Proposal sits at state='ai_proposed' until confirmed.",
		InputSchema: json.RawMessage(updateControlStateInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *UpdateControlStateTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "update_control_state", args)
}

// ===== push_evidence =====

const pushEvidenceInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["control_id", "kind", "result"],
  "properties": {
    "control_id": {
      "type": "string",
      "description": "Control UUID this evidence supports."
    },
    "kind": {
      "type": "string",
      "minLength": 1,
      "description": "Registered evidence_kind (e.g., aws.s3.bucket_encryption_state.v1)."
    },
    "schema_version": {
      "type": "string",
      "description": "Semver of the evidence_kind schema the payload conforms to; defaults to 1.0.0."
    },
    "result": {
      "type": "string",
      "enum": ["pass", "fail", "na", "inconclusive"]
    },
    "observed_at": {
      "type": "string",
      "format": "date-time",
      "description": "ISO-8601 timestamp; defaults to now if omitted. Must be within 24h of the time the proposal is filed and of the time it is confirmed, or it is refused."
    },
    "payload": {
      "type": "object",
      "description": "Evidence payload. Validated against the evidence_kind schema when filed and again at confirm; a non-conforming payload is refused. Bounded."
    }
  }
}`

// PushEvidenceTool files a push_evidence proposal.
type PushEvidenceTool struct {
	client *mcp.Client
}

// NewPushEvidence constructs the tool.
func NewPushEvidence(c *mcp.Client) *PushEvidenceTool {
	return &PushEvidenceTool{client: c}
}

// Definition implements mcp.Tool.
func (t *PushEvidenceTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "push_evidence",
		Description: "Propose an evidence record append. Same wire shape as the push SDK " +
			"(slice 003) but mediated by HITL approval because the LLM is the origin. " +
			"Proposal sits at state='ai_proposed' until a tenant admin confirms. On confirm the " +
			"record goes through the same ingest checks as a push: observed_at within 24h, " +
			"payload valid for the kind's schema.",
		InputSchema: json.RawMessage(pushEvidenceInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *PushEvidenceTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "push_evidence", args)
}

// ===== update_risk_treatment =====

const updateRiskTreatmentInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["risk_id", "treatment"],
  "properties": {
    "risk_id": {
      "type": "string",
      "description": "Risk UUID to update."
    },
    "treatment": {
      "type": "string",
      "enum": ["untreated", "avoid", "accept", "transfer", "mitigate"],
      "description": "untreated = no decision yet. mitigate needs at least one linked control or linked action plan."
    },
    "acceptance_status": {
      "type": "string",
      "enum": ["proposed", "approved"],
      "description": "Required with treatment=accept, forbidden otherwise. proposed = propose accepting the risk (needs justification and accepted_until as the proposed expiry); approved = approve the risk's proposed acceptance until accepted_until, with the confirming person as the approver, who cannot be the proposer unless the organisation allows self-approval. An approved or proposed acceptance is ended in the app (reject, revoke), not here."
    },
    "justification": {
      "type": "string",
      "description": "Required with acceptance_status=proposed: why the risk should be accepted."
    },
    "accepted_until": {
      "type": "string",
      "description": "YYYY-MM-DD, after today. With proposed, the proposed expiry; with approved, the approved expiry."
    },
    "treatment_owner": {
      "type": "string",
      "description": "Optional free text naming who owns the new treatment plan, shown as Owner (unlinked) only while the risk has no owner user. Prefer owner_user_id; ignored when owner_user_id is given."
    },
    "owner_user_id": {
      "type": "string",
      "description": "Optional; the risk's new owner, the UUID of an active user of this organisation. Clears the free-text owner. Do not set treatment_owner with it: the pair is refused. A user of another organisation, a disabled user or an unknown id is refused."
    }
  }
}`

// UpdateRiskTreatmentTool files an update_risk_treatment proposal.
type UpdateRiskTreatmentTool struct {
	client *mcp.Client
}

// NewUpdateRiskTreatment constructs the tool.
func NewUpdateRiskTreatment(c *mcp.Client) *UpdateRiskTreatmentTool {
	return &UpdateRiskTreatmentTool{client: c}
}

// Definition implements mcp.Tool.
func (t *UpdateRiskTreatmentTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "update_risk_treatment",
		Description: "Propose a risk treatment change (and optionally an owner " +
			"reassignment). Proposal sits at state='ai_proposed' until a tenant admin confirms.",
		InputSchema: json.RawMessage(updateRiskTreatmentInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *UpdateRiskTreatmentTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "update_risk_treatment", args)
}

// ===== link_child_risks (#1748) =====

const linkChildRisksInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["parent_risk_id", "child_risk_ids"],
  "properties": {
    "parent_risk_id": {
      "type": "string",
      "description": "UUID of the existing parent risk."
    },
    "child_risk_ids": {
      "type": "array",
      "minItems": 1,
      "maxItems": 100,
      "items": {"type": "string"},
      "description": "UUIDs of existing risks to attach. Each must sit at a lower level than the parent (team < org < company), be scored on the 5x5 grid, and not be the parent or one of its ancestors. A child already attached is left as it is."
    }
  }
}`

// LinkChildRisksTool files a link_child_risks proposal.
type LinkChildRisksTool struct {
	client *mcp.Client
}

// NewLinkChildRisks constructs the tool.
func NewLinkChildRisks(c *mcp.Client) *LinkChildRisksTool {
	return &LinkChildRisksTool{client: c}
}

// Definition implements mcp.Tool.
func (t *LinkChildRisksTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "link_child_risks",
		Description: "Propose attaching existing risks as children of an existing parent risk, " +
			"so they roll up to it. The parent's own score and treatment are not changed. " +
			"Proposal sits at state='ai_proposed' until a tenant admin confirms.",
		InputSchema: json.RawMessage(linkChildRisksInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *LinkChildRisksTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "link_child_risks", args)
}

// ===== unlink_child_risk (#1748) =====

const unlinkChildRiskInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["parent_risk_id", "child_risk_id"],
  "properties": {
    "parent_risk_id": {
      "type": "string",
      "description": "UUID of the parent risk."
    },
    "child_risk_id": {
      "type": "string",
      "description": "UUID of the child risk to detach. It must be linked to the parent."
    }
  }
}`

// UnlinkChildRiskTool files an unlink_child_risk proposal.
type UnlinkChildRiskTool struct {
	client *mcp.Client
}

// NewUnlinkChildRisk constructs the tool.
func NewUnlinkChildRisk(c *mcp.Client) *UnlinkChildRiskTool {
	return &UnlinkChildRiskTool{client: c}
}

// Definition implements mcp.Tool.
func (t *UnlinkChildRiskTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "unlink_child_risk",
		Description: "Propose detaching a child risk from its parent risk. Neither risk is " +
			"deleted. Proposal sits at state='ai_proposed' until a tenant admin confirms.",
		InputSchema: json.RawMessage(unlinkChildRiskInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *UnlinkChildRiskTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	return fileProposal(ctx, t.client, "unlink_child_risk", args)
}

// ===== confirm_write =====

const confirmWriteInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["proposal_id"],
  "properties": {
    "proposal_id": {
      "type": "string",
      "description": "Proposal UUID to confirm. The caller's credential MUST be a tenant admin."
    }
  }
}`

type confirmWriteArgs struct {
	ProposalID string `json:"proposal_id"`
}

// ConfirmWriteTool dispatches to POST /v1/mcp/write-proposals/{id}/confirm.
// The platform requires a tenant admin server-side (#2428).
type ConfirmWriteTool struct {
	client *mcp.Client
}

// NewConfirmWrite constructs the tool.
func NewConfirmWrite(c *mcp.Client) *ConfirmWriteTool {
	return &ConfirmWriteTool{client: c}
}

// Definition implements mcp.Tool.
func (t *ConfirmWriteTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "confirm_write",
		Description: "Confirm an ai_proposed write proposal. Requires the caller's credential " +
			"to be a tenant admin; the platform runs the canonical Applier inside the " +
			"same transaction as the state flip. Idempotent: a second call on an applied " +
			"proposal returns a 409 conflict.",
		InputSchema: json.RawMessage(confirmWriteInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *ConfirmWriteTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in confirmWriteArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	if _, err := parseUUIDArg("proposal_id", in.ProposalID); err != nil {
		return nil, err
	}
	var resp proposalEnvelope
	if err := t.client.PostJSON(ctx,
		"/v1/mcp/write-proposals/"+in.ProposalID+"/confirm", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Proposal, nil
}

// ===== list_my_proposals / withdraw_proposal (#3228) =====

const listMyProposalsInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "state": {
      "type": "string",
      "enum": ["ai_proposed", "applied", "rejected", "withdrawn"],
      "description": "Optional; only proposals in this state. ai_proposed = still pending."
    }
  }
}`

// ListMyProposalsTool lists the proposals the caller filed.
type ListMyProposalsTool struct {
	client *mcp.Client
}

// NewListMyProposals constructs the tool.
func NewListMyProposals(c *mcp.Client) *ListMyProposalsTool {
	return &ListMyProposalsTool{client: c}
}

// Definition implements mcp.Tool.
func (t *ListMyProposalsTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "list_my_proposals",
		Description: "List the write proposals you filed, newest first, with each one's " +
			"state (ai_proposed = pending, applied, rejected, withdrawn) and, when " +
			"rejected, the reason. Other people's proposals are not listed.",
		InputSchema: json.RawMessage(listMyProposalsInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *ListMyProposalsTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		State string `json:"state"`
	}
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	params := url.Values{"mine": {"true"}}
	if in.State != "" {
		params.Set("state", in.State)
	}
	var resp map[string]any
	if err := t.client.Get(ctx, "/v1/mcp/write-proposals", params, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

const withdrawProposalInputSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["proposal_id"],
  "properties": {
    "proposal_id": {
      "type": "string",
      "description": "UUID of a pending proposal you filed."
    }
  }
}`

// WithdrawProposalTool dispatches to
// POST /v1/mcp/write-proposals/{id}/withdraw.
type WithdrawProposalTool struct {
	client *mcp.Client
}

// NewWithdrawProposal constructs the tool.
func NewWithdrawProposal(c *mcp.Client) *WithdrawProposalTool {
	return &WithdrawProposalTool{client: c}
}

// Definition implements mcp.Tool.
func (t *WithdrawProposalTool) Definition() mcp.ToolDefinition {
	return mcp.ToolDefinition{
		Name: "withdraw_proposal",
		Description: "Withdraw a pending write proposal you filed, which frees a place " +
			"under the pending-proposal limit. Nothing in the program changes. A " +
			"proposal already applied, rejected or withdrawn cannot be withdrawn.",
		InputSchema: json.RawMessage(withdrawProposalInputSchema),
	}
}

// Handle implements mcp.Tool.
func (t *WithdrawProposalTool) Handle(ctx context.Context, args json.RawMessage) (any, error) {
	var in confirmWriteArgs
	if err := strictDecode(args, &in); err != nil {
		return nil, err
	}
	id, err := parseUUIDArg("proposal_id", in.ProposalID)
	if err != nil {
		return nil, err
	}
	var resp proposalEnvelope
	if err := t.client.PostJSON(ctx,
		"/v1/mcp/write-proposals/"+id.String()+"/withdraw", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Proposal, nil
}

// ===== shared file-proposal helper =====

// fileProposal POSTs a draft proposal and returns the proposal envelope.
// All four write tools share this helper; the tool-specific schema is
// enforced via strictDecode + the per-tool inputSchema declaration the
// MCP client consumes.
func fileProposal(ctx context.Context, c *mcp.Client, toolName string, rawArgs json.RawMessage) (any, error) {
	// We let the platform re-validate the tool_input; the local check is
	// "JSON well-formed" + "non-empty for tools that require arguments".
	if len(rawArgs) == 0 {
		return nil, fmt.Errorf("%s requires arguments", toolName)
	}
	// Defense-in-depth: strictDecode against a generic map catches a
	// non-object payload (e.g., LLM sends a bare string). Pure validation
	// — we forward the raw JSON to the platform, not the decoded map.
	var probe map[string]any
	if err := strictDecode(rawArgs, &probe); err != nil {
		return nil, err
	}
	if !json.Valid(rawArgs) {
		return nil, fmt.Errorf("%s: arguments is not valid JSON", toolName)
	}

	req := proposalCreateReq{
		ToolName:       toolName,
		ToolInput:      rawArgs,
		AIModelName:    AIModelName,
		AIModelVersion: AIModelVersion,
	}
	var resp proposalEnvelope
	if err := c.PostJSON(ctx, "/v1/mcp/write-proposals", req, &resp); err != nil {
		return nil, err
	}
	return resp.Proposal, nil
}

// AllWrites returns the write-proposal tools wired against the
// given mcp.Client. The order matches mcp.CanonicalWriteToolOrder; the
// reads-vs-writes split lives in tools.AllWithWrites for the top-level
// tools.All caller.
func AllWrites(client *mcp.Client) []mcp.Tool {
	return []mcp.Tool{
		NewCreateRisk(client),
		NewUpdateControlState(client),
		NewPushEvidence(client),
		NewUpdateRiskTreatment(client),
		NewLinkChildRisks(client),
		NewUnlinkChildRisk(client),
		NewConfirmWrite(client),
		NewListMyProposals(client),
		NewWithdrawProposal(client),
	}
}

// AllWithWrites returns the combined slice-172 read tools + slice-173
// write tools. cmd/atlas-mcp/main.go calls this; the older tools.All
// (six read tools) stays unchanged for backwards-compat with any
// out-of-tree consumer.
func AllWithWrites(client *mcp.Client) []mcp.Tool {
	return append(All(client), AllWrites(client)...)
}

// parseProposalID is a tiny defensive helper used by confirm_write.
// Kept as a package-level fn so the tool layer can grow a sibling
// reject_write tool later without re-typing the same one-liner.
//
//nolint:unused // reserved for slice-174 reject_write
func parseProposalID(id string) (uuid.UUID, error) {
	if id == "" {
		return uuid.Nil, fmt.Errorf("proposal_id is required")
	}
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, fmt.Errorf("proposal_id must be UUID: %w", err)
	}
	return u, nil
}
