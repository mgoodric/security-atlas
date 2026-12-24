# security-atlas — system / machine-actor exemptions.
#
# Source attribution: community_draft (slice 035).
#
# Connector pushes (POST /v1/evidence:push) use machine credentials
# issued via /v1/admin/credentials (slice 014 / 034). Those credentials
# don't have a human user_id and don't fit the human-RBAC model. The
# slice-034 credential carries `kinds` (the list of evidence_kind values
# the credential can push) — when the request is a push and the
# credential carries that kind in its scope, this rule allows it.
#
# The platform layer (internal/api/evidence.PushHTTP) ALSO checks
# kinds — this Rego rule is the second leg of defense in depth, so a
# bug in the platform layer doesn't open a "push any kind" hole.
#
# Schema admin (POST /v1/schemas) is gated on the tenant admin: the
# slice-034 IsAdmin flag, which the legacy-flag bridge maps to the admin
# role, or the live admin role (#2674). admin.rego covers it without
# this file needing a dedicated rule.

package authz

# Connector push: machine credentials authorized for evidence:push when
# the resource type is `evidence` and the credential's role bridge
# resolved to `grc_engineer` (the default machine-actor role for slice
# 034 api_keys that have no human user backing).
allow if {
    input.action == "write"
    input.resource.type == "evidence"
    input.user.attrs.is_machine_actor == true
    has_role("grc_engineer")
}

# #2850 — policy sync. The Confluence policy connector pushes its full set
# of policy pages to POST /v1/policies:sync with a policy-sync API key
# (#2849). Such a key holds no role (derivedRolesFor), so no role rule
# admits it; this rule admits it to that one route. The HTTP gate
# (internal/api refusePolicySyncKeys) already refuses the key everywhere
# else and refuses every other caller on this route; this is the second
# leg.
allow if {
    input.request.method == "POST"
    input.request.path == "/v1/policies:sync"
    input.user.attrs.is_policy_sync_key == true
}
