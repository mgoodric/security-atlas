package adminauditlog

import (
	"encoding/json"
	"net/http"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/audit/unifiedlog"
	"github.com/mgoodric/security-atlas/internal/auth/jwtmw"
	"github.com/mgoodric/security-atlas/internal/authz"
	"github.com/mgoodric/security-atlas/internal/boardnarrative"
)

// kindSourceResource names, for each unified-log kind, the OPA resource
// type whose read decides whether a caller may see that kind's payload
// (#2375). A caller who could not read the row's source resource gets the
// row's envelope (time, actor, kind, target, action) with a null payload,
// so the trail of who did what stays complete while the content stays
// behind the source's own read rule.
//
// Kinds absent from this map (and `me`, handled by payloadGate.keep) keep
// no payload for a non-admin caller: a new kind fails closed until it is
// mapped here.
var kindSourceResource = map[unifiedlog.Kind]string{
	// decision_audit_log is read at /v1/admin/audit-log.
	unifiedlog.KindDecision:  "admin",
	unifiedlog.KindEvidence:  "evidence",
	unifiedlog.KindException: "exceptions",
	// Samples are read through their audit period; the per-period
	// samples rule needs attrs a kind-wide decision does not have.
	unifiedlog.KindSample:          "audit-periods",
	unifiedlog.KindAuditPeriod:     "audit-periods",
	unifiedlog.KindAggregationRule: "aggregation-rules",
	// Feature flags are read at /v1/admin/features.
	unifiedlog.KindFeatureFlag:    "admin",
	unifiedlog.KindWalkthrough:    "walkthroughs",
	unifiedlog.KindFrameworkScope: "framework-scopes",
	// Taxonomy rows are risk categories, read at /v1/risks/categories.
	unifiedlog.KindTaxonomy:       "risks",
	unifiedlog.KindMappingOverlay: "mapping-overlays",
	// Control import rows are read with the controls they create.
	unifiedlog.KindControlImport: "controls",
	// Risk rows (#1954) are read at /v1/risks/{id}/audit-log.
	unifiedlog.KindRisk: "risks",
	// Posture targets are set and read under /v1/framework-scopes.
	unifiedlog.KindPostureTarget: "framework-scopes",
	// Module access (#2172) is set at /v1/admin/users/{id}/module-access.
	unifiedlog.KindModuleAccess: "admin",
	// Vendor owner changes (#2450) are read with the vendor at
	// /v1/vendors.
	unifiedlog.KindVendor: "vendors",
	// Carry-forward rows (#3179) are written by a tenant admin through
	// /v1/controls/{id}/carry-forward and read with the controls.
	unifiedlog.KindControlCarryForward: "controls",
	unifiedlog.KindControlAnchorChoice: "controls",
	// Framework imports (#3219) are read with the framework.
	unifiedlog.KindFrameworkImport: "frameworks",
	// SCIM and group-mapping rows (#3412) come from the identity provider
	// and change users and their roles: tenant administration.
	unifiedlog.KindSCIM:      "admin",
	unifiedlog.KindGroupRole: "admin",
}

// kindSourceAdminSegment names, for a kind whose source resource is
// "admin", the /v1/admin/<segment> its rows are read at. admin.rego decides
// per segment (#2503): a tenant admin by role reaches only the
// tenant-scoped ones, and `users` is tenant-admin only, so one shared
// "admin" answer would be wrong for every kind but one.
var kindSourceAdminSegment = map[unifiedlog.Kind]string{
	unifiedlog.KindDecision:     "audit-log",
	unifiedlog.KindFeatureFlag:  "features",
	unifiedlog.KindModuleAccess: "users",
	unifiedlog.KindSCIM:         "users",
	unifiedlog.KindGroupRole:    "users",
}

// sourceKey is the cache key and decision target for kind: its resource
// type, plus its /v1/admin segment when the type is "admin".
func sourceKey(kind unifiedlog.Kind) (resource, segment string, ok bool) {
	resource, ok = kindSourceResource[kind]
	if !ok {
		return "", "", false
	}
	return resource, kindSourceAdminSegment[kind], true
}

// payloadGate decides, per row, whether the caller sees payload_json. It
// evaluates the caller's OPA read once per source resource when it is
// built, before the handler opens its transaction, so the engine's role
// lookup never runs while the transaction holds a connection.
type payloadGate struct {
	r       *http.Request
	engine  *authz.Engine
	admin   bool
	self    string
	allowed map[string]bool
}

// newPayloadGate builds the gate for one request. self is the caller's
// identity as it appears in a me row's actor_id. An admin keeps every
// payload. Without an engine a non-admin keeps none: the gate fails
// closed rather than trusting the route-level admit.
func (h *Handler) newPayloadGate(r *http.Request, self string) *payloadGate {
	// A JWT caller's id carries a "user:" prefix that me_audit_log's
	// user_id does not.
	g := &payloadGate{r: r, engine: h.engine, self: jwtmw.SubjectUserID(self), allowed: map[string]bool{}}
	cred, _ := authctx.CredentialFromContext(r.Context())
	// An admin is a caller who may manage the tenant's users (#2503).
	g.admin = cred.IsAdmin || g.decide("write", "admin", "users")
	if g.admin {
		return g
	}
	for kind := range kindSourceResource {
		resource, segment, _ := sourceKey(kind)
		key := resource + "/" + segment
		if _, seen := g.allowed[key]; !seen {
			g.allowed[key] = g.decide("read", resource, segment)
		}
	}
	return g
}

// keep reports whether e's payload may be shown to the caller.
func (g *payloadGate) keep(e unifiedlog.Entry) bool {
	if g.admin {
		return true
	}
	if e.Kind == unifiedlog.KindMe {
		// A me row is another user's own settings and activity; only
		// that user (or an admin, above) sees its before/after.
		return g.self != "" && e.ActorID == g.self
	}
	resource, segment, ok := sourceKey(e.Kind)
	if !ok {
		return false
	}
	return g.allowed[resource+"/"+segment]
}

// apply nulls the payload of every entry the caller may not see. A board
// narrative approval is cut down instead of nulled (#3508).
func (g *payloadGate) apply(entries []unifiedlog.Entry) {
	for i := range entries {
		if entries[i].Kind == unifiedlog.KindDecision && entries[i].Action == boardnarrative.ActionApprove {
			entries[i].PayloadJSON = g.narrativeApproval(entries[i])
			continue
		}
		if !g.keep(entries[i]) {
			entries[i].PayloadJSON = nil
		}
	}
}

// narrativeApprovalFields is what a caller other than a tenant admin reads of
// a board narrative approval.
var narrativeApprovalFields = []string{
	"section", "period_end", "model_name", "model_version", "prompt_version", "text_changed",
}

// narrativeApproval is the payload of a board narrative approval row (#3508),
// with its reason as an object. The difference repeats the model draft, which
// GET /v1/board/narrative gives tenant admins only, so everyone else gets the
// row without it. Who may see the rest: callers who read decision rows, and
// callers who read audit periods, which adds auditors. A payload that does not
// parse is shown to a tenant admin as stored and to nobody else.
func (g *payloadGate) narrativeApproval(e unifiedlog.Entry) []byte {
	if !g.admin && !g.keep(e) && !g.allowed["audit-periods/"] {
		return nil
	}
	var payload map[string]any
	var reason string
	var record map[string]any
	if json.Unmarshal(e.PayloadJSON, &payload) == nil {
		reason, _ = payload["reason"].(string)
	}
	if json.Unmarshal([]byte(reason), &record) != nil || record == nil {
		if g.admin {
			return e.PayloadJSON
		}
		return nil
	}
	if !g.admin {
		// An allow list, so a field added to the record stays withheld
		// until it is named here.
		shown := map[string]any{}
		for _, k := range narrativeApprovalFields {
			shown[k] = record[k]
		}
		record = shown
	}
	payload["reason"] = record
	out, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return out
}

// decide runs one OPA decision for the caller against a resource type and,
// for "admin", its /v1/admin segment. A nil engine or an engine error
// denies.
func (g *payloadGate) decide(action, resource, segment string) bool {
	if g.engine == nil {
		return false
	}
	in := authz.BuildInput(g.r, nil)
	in.Action = action
	in.Resource.Type = resource
	in.Resource.ID = segment
	d, err := g.engine.Decide(g.r.Context(), in)
	return err == nil && d.Allow
}
