// Slice 370 — admin surfaces, extracted from the former `web/lib/api.ts`
// god-file. Co-locates the credentials (slice 034/060), feature flags
// (slice 059/060), super-admins (slice 142), tenants (slice 143), demo
// seed (slice 278), and SSO config (slice 063) clients — all bind to the
// `/v1/admin/*` surface and the admin section consumes them together
// (decision D1: the admin domain IS one domain).

import { apiBaseURL, APIError } from "./base";
import { apiFetch, upstreamErrorMessage } from "./_shared";
import { keyActionRefused } from "./key-actions";

// ===== Slice 060 — Admin settings (API keys + features) =====
//
// The admin section binds to three already-shipped backend surfaces:
//   * /v1/admin/credentials (slice 034 — issue / list / rotate / revoke)
//   * /v1/admin/features    (slice 059 — list + per-key PATCH)
//   * cred.IsAdmin          (slice 034 — boolean on the calling credential)
//
// SSO config CRUD, the user/roles list, and a unified audit-log read
// model are NOT on main as of slice 060; those page surfaces ship as
// empty-state placeholders that name the missing endpoint and the
// follow-up slice. See `Plans/canvas/10-roadmap.md` and the slice 060 PR
// description for the gap inventory.

export type AdminCredential = {
  id: string;
  tenant_id: string;
  scope_predicate: string;
  allowed_kinds: string[];
  last4: string;
  issued_at: string;
  last_used_at?: string | null;
  is_admin: boolean;
  is_approver: boolean;
  owner_roles: string[];
  rotated_from?: string | null;
  // IssuedAt + TTL; absent for a key that never expires.
  expires_at?: string | null;
  // The admin who minted the key, for attribution only (#1947).
  minted_by?: string | null;
  // The admin-chosen name for the key (#2384); absent when it has none.
  label?: string | null;
  // Why the key exists when it is not an ordinary key (#2849):
  // "policy-sync" (may only sync policies) or "bootstrap-recovery".
  purpose?: string | null;
  // Set on a rotated-out key (#3391): the end of its grace period. The key
  // stops working then, or at expires_at if that comes first.
  retires_at?: string | null;
};

export type AdminCredentialListResponse = { items: AdminCredential[] };

export type AdminCredentialIssueRequest = {
  scope_predicate: string;
  allowed_kinds: string[];
  ttl_seconds: number;
  is_admin: boolean;
  is_approver: boolean;
  owner_roles: string[];
  // Optional name for the key (#2384); trimmed, at most 100 characters.
  label?: string;
};

export type AdminCredentialIssueResponse = {
  id: string;
  tenant_id: string;
  bearer_token: string;
  last4: string;
  issued_at: string;
  expires_at?: string;
  label?: string;
};

export type AdminCredentialRotateResponse = {
  id: string;
  bearer_token: string;
  last4: string;
  predecessor_expires_at: string;
};

// listAdminCredentials lists the tenant's keys. With mintedBy (#1953) the
// upstream narrows to the live keys that user minted.
export async function listAdminCredentials(
  bearer: string,
  mintedBy?: string,
  ownedBy?: string,
): Promise<AdminCredential[]> {
  const query = new URLSearchParams();
  if (mintedBy) query.set("minted_by", mintedBy);
  if (ownedBy) query.set("owned_by", ownedBy);
  const qs = query.size > 0 ? `?${query}` : "";
  const res = await apiFetch(`/v1/admin/credentials${qs}`, bearer);
  const body = (await res.json()) as AdminCredentialListResponse;
  return body.items;
}

export async function issueAdminCredential(
  bearer: string,
  body: AdminCredentialIssueRequest,
): Promise<AdminCredentialIssueResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/credentials`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    throw new APIError(res.status, `${res.status} ${res.statusText}`);
  }
  return (await res.json()) as AdminCredentialIssueResponse;
}

export async function rotateAdminCredential(
  bearer: string,
  id: string,
): Promise<AdminCredentialRotateResponse> {
  const res = await fetch(
    `${apiBaseURL()}/v1/admin/credentials/${encodeURIComponent(id)}/rotate`,
    {
      method: "POST",
      headers: { Authorization: `Bearer ${bearer}` },
    },
  );
  if (!res.ok) {
    // A refused rotate says what to do instead, so the text reaches the page.
    throw new APIError(
      res.status,
      await upstreamErrorMessage(res, keyActionRefused("rotate")),
    );
  }
  return (await res.json()) as AdminCredentialRotateResponse;
}

export async function revokeAdminCredential(
  bearer: string,
  id: string,
): Promise<void> {
  const res = await fetch(
    `${apiBaseURL()}/v1/admin/credentials/${encodeURIComponent(id)}/revoke`,
    {
      method: "POST",
      headers: { Authorization: `Bearer ${bearer}` },
    },
  );
  if (!res.ok) {
    throw new APIError(
      res.status,
      await upstreamErrorMessage(res, keyActionRefused("revoke")),
    );
  }
}

export type FeatureFlag = {
  key: string;
  enabled: boolean;
  description: string;
  category: string;
  last_changed_by?: string;
  last_changed_at?: string | null;
  has_override: boolean;
  /** #2171: the module the flag belongs to, from the server's registry. */
  module?: string;
  module_name?: string;
  /** True for the module's own switch; false for a feature inside it. */
  module_switch?: boolean;
  /** True when the module is core: always on, with no switch of its own. */
  module_core?: boolean;
  /** A feature's display name. */
  feature_name?: string;
};

export type FeatureFlagListResponse = { items: FeatureFlag[] };

export type FeatureFlagPatchResponse = {
  key: string;
  enabled: boolean;
  has_override: boolean;
};

export async function listFeatureFlags(bearer: string): Promise<FeatureFlag[]> {
  const res = await apiFetch(`/v1/admin/features`, bearer);
  const body = (await res.json()) as FeatureFlagListResponse;
  return body.items;
}

export async function patchFeatureFlag(
  bearer: string,
  key: string,
  body: { enabled: boolean; reason?: string },
): Promise<FeatureFlagPatchResponse> {
  const res = await fetch(
    `${apiBaseURL()}/v1/admin/features/${encodeURIComponent(key)}`,
    {
      method: "PATCH",
      headers: {
        Authorization: `Bearer ${bearer}`,
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    },
  );
  if (!res.ok) {
    throw new APIError(res.status, `${res.status} ${res.statusText}`);
  }
  return (await res.json()) as FeatureFlagPatchResponse;
}

// ===== Slice 142 — super_admin management surface =====
//
// Wire shape mirrors `internal/api/adminsuperadmins/handler.go`:
//   GET    /v1/admin/super-admins              -> super_admin rows + ended grants
//   POST   /v1/admin/super-admins              -> grant a super_admin
//   DELETE /v1/admin/super-admins/{user_id}    -> demote a super_admin (204)
//
// The handler is super_admin-gated; non-super_admin callers receive
// 403 from the upstream which the BFF passes through.

export type SuperAdminRow = {
  user_id: string;
  granted_at: string;
  granted_via:
    | "bootstrap_first_install"
    | "manual_grant"
    | "single_tenant_upgrade";
  display_name?: string | null;
  email?: string | null;
  // Absent when the server cannot tell.
  can_sign_in?: boolean;
};

// #3530: one ended grant, newest first.
export type EndedSuperAdminGrant = {
  id: string;
  user_id: string;
  ended_at: string;
  // Absent when the account is gone or cannot be named.
  display_name?: string;
  // Absent when the audit record carries none.
  cause?: "demoted" | "membership_removed" | "account_reactivated";
};

export type SuperAdminListResponse = {
  items: SuperAdminRow[];
  // null when the platform did not send the list: it could not read it, or
  // it predates it. An empty list means no grant has ended.
  ended: EndedSuperAdminGrant[] | null;
};

export async function listSuperAdmins(
  bearer: string,
): Promise<SuperAdminListResponse> {
  const res = await apiFetch(`/v1/admin/super-admins`, bearer);
  const body = (await res.json()) as Partial<SuperAdminListResponse>;
  return { items: body.items ?? [], ended: body.ended ?? null };
}

export async function grantSuperAdmin(
  bearer: string,
  userID: string,
): Promise<SuperAdminRow> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/super-admins`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ user_id: userID }),
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as SuperAdminRow;
}

export async function demoteSuperAdmin(
  bearer: string,
  userID: string,
): Promise<void> {
  const res = await fetch(
    `${apiBaseURL()}/v1/admin/super-admins/${encodeURIComponent(userID)}`,
    {
      method: "DELETE",
      headers: { Authorization: `Bearer ${bearer}` },
    },
  );
  if (!res.ok && res.status !== 204) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
}

// ===== Slice 143 — Admin tenants (create-tenant flow, super_admin-gated) =====
//
// Wire shape mirrors `internal/api/admintenants/handler.go`:
//   GET   /v1/admin/tenants   -> { items: TenantRow[] }
//   POST  /v1/admin/tenants   -> { tenant: TenantRow, creator_admin_user_id?: string }
//
// Both routes are super_admin-gated server-side. The frontend renders
// the list + a "Create tenant" form (name + slug + "Join as admin"
// checkbox) on /admin/tenants.

export type TenantRow = {
  id: string;
  name: string;
  slug?: string | null;
  is_bootstrap_tenant: boolean;
  created_at: string;
  created_by_user_id?: string | null;
};

export type TenantListResponse = { items: TenantRow[] };

export type CreateTenantRequest = {
  name: string;
  slug: string;
  creator_joins_as?: "admin" | "none";
};

export type CreateTenantResponse = {
  tenant: TenantRow;
  creator_admin_user_id?: string | null;
};

export async function listAdminTenants(bearer: string): Promise<TenantRow[]> {
  const res = await apiFetch(`/v1/admin/tenants`, bearer);
  const body = (await res.json()) as TenantListResponse;
  return body.items ?? [];
}

export async function createAdminTenant(
  bearer: string,
  req: CreateTenantRequest,
): Promise<CreateTenantResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/tenants`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(req),
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as CreateTenantResponse;
}

// ===== Slice 479 — Admin user-management surface (binds to slice 478) =====
//
// Wire shape mirrors `internal/api/adminusers/{handler,assign}.go`:
//
//   GET  /v1/admin/users          -> super_admin: CrossTenantListResponse
//                                    (items carry tenant_id); tenant-admin:
//                                    the slice-062 ListResponse (no tenant_id).
//   POST /v1/admin/users/assign   -> {user_id?, tenant_id, roles[], self_assign?}
//                                    -> AssignResponse
//   POST /v1/admin/users/revoke   -> {user_id, tenant_id, remove_membership?}
//                                    -> 204 No Content
//
// Authority is enforced SERVER-SIDE (slice 478 D3): cross-tenant writes /
// the cross-tenant list require the super_admin JWT claim; within-tenant
// is allowed for a tenant-admin. The BFF forwards the bearer and passes
// the upstream status + error through verbatim (P0-479-1: the UI does NOT
// enforce authz; it surfaces the server's decisions honestly).

// AdminUserRow is the UNION of the within-tenant and cross-tenant list
// rows. `tenant_id` is present ONLY on the super_admin cross-tenant shape;
// its presence is how the UI detects super_admin scope (P0-479-2: a
// tenant-admin never receives cross-tenant rows, so never sees the
// cross-tenant controls).
export type AdminUserRow = {
  id: string;
  email: string;
  display_name: string;
  status: string;
  roles: string[];
  // #2172: the member's module access, within-tenant list only: null for
  // all modules, else the optional-module keys. Ignored for admins and
  // auditors.
  module_access?: string[] | null;
  // #3226: a reset link can be issued for this account.
  has_local_password?: boolean;
  // Cross-tenant (super_admin) only:
  tenant_id?: string;
  idp_issuer?: string;
  idp_subject?: string;
};

// AdminUserListResult carries the rows plus the derived super_admin scope
// flag and the next-page cursor.
export type AdminUserListResult = {
  items: AdminUserRow[];
  next_cursor?: string;
  // crossTenant is true when the upstream returned the super_admin
  // cross-tenant shape (every item carried a tenant_id). Derived, not a
  // wire field — see deriveCrossTenant.
  cross_tenant: boolean;
};

export type AssignUserRequest = {
  user_id?: string;
  tenant_id: string;
  roles: string[];
  self_assign?: boolean;
};

export type AssignUserResponse = {
  user_id: string;
  tenant_id: string;
  roles: string[];
  idp_issuer: string;
  idp_subject: string;
  membership_created: boolean;
  // #3288: what re-adding this account did about a super admin grant.
  super_admin_grant?: "restored" | "held_no_sign_in" | "not_restored";
};

export type RevokeUserRequest = {
  user_id: string;
  tenant_id: string;
  remove_membership?: boolean;
};

// #3288: removing a membership ended the account's super admin grant, or kept
// the only grant on an account that already could not sign in. Any other
// revoke is a 204, which reads as {}.
export type RevokeUserResult = {
  super_admin_grant?: "ended" | "held_no_sign_in";
};

// deriveCrossTenant reports whether the upstream list response is the
// super_admin cross-tenant shape. The cross-tenant shape tags every row
// with a non-empty tenant_id; the within-tenant shape omits it. An empty
// list is treated as within-tenant (the safe default — no cross-tenant
// controls), which is correct: an empty cross-tenant list means there is
// nothing to act on cross-tenant anyway. Exported for unit testing.
export function deriveCrossTenant(items: AdminUserRow[]): boolean {
  return (
    items.length > 0 &&
    items.every((it) => typeof it.tenant_id === "string" && it.tenant_id !== "")
  );
}

export async function listAdminUsers(
  bearer: string,
  opts: { cursor?: string; limit?: number } = {},
): Promise<AdminUserListResult> {
  const qs = new URLSearchParams();
  if (opts.cursor) qs.set("cursor", opts.cursor);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await apiFetch(`/v1/admin/users${suffix}`, bearer);
  const body = (await res.json()) as {
    items?: AdminUserRow[];
    next_cursor?: string;
  };
  const items = body.items ?? [];
  return {
    items,
    next_cursor: body.next_cursor,
    cross_tenant: deriveCrossTenant(items),
  };
}

export async function assignAdminUser(
  bearer: string,
  req: AssignUserRequest,
): Promise<AssignUserResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/users/assign`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(req),
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as AssignUserResponse;
}

export async function revokeAdminUser(
  bearer: string,
  req: RevokeUserRequest,
): Promise<RevokeUserResult> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/users/revoke`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(req),
  });
  if (!res.ok && res.status !== 204) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return res.status === 204 ? {} : ((await res.json()) as RevokeUserResult);
}

// ===== Slice 278 — Admin demo-seed UI (binds to internal/api/admindemo) =====
//
// Wire shape mirrors `internal/api/admindemo/handler.go`:
//
//   GET    /v1/admin/demo/status     -> {enabled: boolean}
//   POST   /v1/admin/demo/seed       -> seed summary
//   POST   /v1/admin/demo/teardown   -> {tenant_slug, status: "deleted"}
//
// 409 {code: "feature_not_enabled"} from /seed or /teardown means the
// env-var gate is unset (#2730; a 503 before). The frontend shows the
// "feature disabled" banner from the /status probe; a 409 that races it
// shows its wording in the error Alert, and a 5xx shows the status line.
//
// One 503 is not a failure: {code: "teardown_busy"} with Retry-After means
// the teardown gave up waiting for the audit_periods lock, rolled back and
// deleted nothing (#3094). The BFF passes the code and Retry-After through
// and the page tells the operator to retry (#3096).

export type DemoStatusResponse = {
  enabled: boolean;
};

export type DemoSeedResponse = {
  tenant_id: string;
  tenant_slug: string;
  controls: number;
  risks: number;
  evidence: number;
  audit_periods: number;
  samples: number;
  idempotent: boolean;
};

export type DemoTeardownResponse = {
  tenant_slug: string;
  status: string;
};

export async function getAdminDemoStatus(
  bearer: string,
): Promise<DemoStatusResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/demo/status`, {
    headers: { Authorization: `Bearer ${bearer}` },
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as DemoStatusResponse;
}

export async function postAdminDemoSeed(
  bearer: string,
): Promise<DemoSeedResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/demo/seed`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as DemoSeedResponse;
}

export async function postAdminDemoTeardown(
  bearer: string,
): Promise<DemoTeardownResponse> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/demo/teardown`, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
  });
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res.clone());
    let code: string | undefined;
    try {
      code = ((await res.json()) as { code?: string }).code;
    } catch {
      /* body not JSON — no code */
    }
    throw new DemoTeardownError(
      res.status,
      msg,
      code,
      res.headers.get("Retry-After") ?? undefined,
    );
  }
  return (await res.json()) as DemoTeardownResponse;
}

// DEMO_TEARDOWN_BUSY is the code on the teardown's lock-timeout 503.
export const DEMO_TEARDOWN_BUSY = "teardown_busy";

// DemoTeardownError is an APIError that also carries the upstream
// Retry-After, so the BFF can pass it through on teardown_busy.
export class DemoTeardownError extends APIError {
  retryAfter?: string;
  constructor(
    status: number,
    message: string,
    code?: string,
    retryAfter?: string,
  ) {
    super(status, message, code);
    this.retryAfter = retryAfter;
  }
}

// ===== Slice 063 — Admin SSO config (binds to slice 062 backend) =====
//
// Wire shape mirrors `internal/api/adminsso/handler.go`:
//   GET   /v1/admin/sso   -> AdminSSOConfig sans client_secret (404 = unset)
//   PATCH /v1/admin/sso   -> upsert; empty client_secret => leave existing
//   DELETE /v1/admin/sso  -> AdminSSODeleteResult (#2760)
//
// client_secret is NEVER returned from GET. The UI keeps the input
// password-typed and treats an empty submit as "leave existing" per
// slice 062's handler contract (slice 034 AC-9 / write-once secret).

export type AdminSSOConfig = {
  id: string;
  name: string;
  issuer_url: string;
  client_id: string;
  redirect_url: string;
  allowed_email_domains: string[];
  // #1944 D3: let a sign-in whose ID token omits email_verified link to a
  // SCIM-provisioned user by email. Off (strict) by default.
  trust_unverified_email_for_link: boolean;
  created_at: string;
  updated_at: string;
  // #2760: what DELETE would remove. GET only; absent on a PATCH response.
  mapping_count?: number;
  derived_role_count?: number;
};

// #2760: DELETE /v1/admin/sso response.
export type AdminSSODeleteResult = {
  config_id: string;
  mapping_count: number;
  revoked_role_count: number;
  affected_user_count: number;
};

export type AdminSSOPatchRequest = {
  issuer_url: string;
  client_id: string;
  client_secret?: string;
  redirect_url: string;
  allowed_email_domains: string[];
  trust_unverified_email_for_link?: boolean;
};

// getAdminSSO returns the tenant's primary IdP config, or null if none
// is set yet (upstream 404). Throws on any other non-2xx.
export async function getAdminSSO(
  bearer: string,
): Promise<AdminSSOConfig | null> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/sso`, {
    headers: { Authorization: `Bearer ${bearer}` },
  });
  if (res.status === 404) return null;
  if (!res.ok) {
    throw new APIError(res.status, `${res.status} ${res.statusText}`);
  }
  return (await res.json()) as AdminSSOConfig;
}

export async function patchAdminSSO(
  bearer: string,
  body: AdminSSOPatchRequest,
): Promise<AdminSSOConfig> {
  const res = await fetch(`${apiBaseURL()}/v1/admin/sso`, {
    method: "PATCH",
    headers: {
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    },
    body: JSON.stringify(body),
  });
  if (!res.ok) {
    // Bubble up the upstream JSON body's `error` field for UI display
    // (slice 062 always returns {error: string} on non-2xx).
    const msg = await upstreamErrorMessage(res);
    throw new APIError(res.status, msg);
  }
  return (await res.json()) as AdminSSOConfig;
}
