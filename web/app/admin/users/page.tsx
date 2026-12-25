// Slice 479 — /admin/users (wires the slice-060 scaffold to slice 478).
//
// The slice-060 page was a scaffold: the role-permission matrix plus a
// placeholder user table, documenting a backend gap ("no /v1/admin/users
// HTTP endpoint"). Slice 478 shipped that endpoint (list + assign +
// revoke, with the super-admin cross-tenant surface and the self-assign
// path); this slice makes it usable.
//
// What this page DOES:
//   - Lists users with tenant + roles from GET /api/admin/users (AC-1).
//     For a super_admin the response is the cross-tenant shape (each row
//     carries tenant_id); for a tenant-admin it is the within-tenant
//     shape. The page derives `crossTenant` from the response and gates
//     the cross-tenant controls on it (P0-479-2 — a tenant-admin sees no
//     cross-tenant controls).
//   - Assign-to-tenant: a dialog (user_id + tenant_id + role checkboxes)
//     posts to /api/admin/users; on success the list refetches and the
//     inline result surfaces (AC-2).
//   - Revoke: a per-row action behind a confirm dialog (AC-3), in the
//     row menu; withheld, with the reason, from a tenant's only active
//     admin (#2090).
//   - Self-assign: "Add me to a tenant" for super_admins; on success the
//     UI explains a re-auth (full re-login) is needed before the new
//     tenant appears in the switcher, and links to the sign-in flow
//     (AC-4 / P0-479-3 — NO auto-switch).
//
// AUTHZ-HONEST (AC-5 / P0-479-1): the server (478) is the gate. This page
// surfaces the server's decisions honestly: cross-tenant controls render
// only when the response proves super_admin scope, and any 403 from a
// mutation renders as a clear inline error, never a dead button or a
// silent failure.
//
// The slice-060 role-permission matrix is retained below the user table
// (AC-1 "retained or linked"). It remains the canonical role reference.

"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button, buttonVariants } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPortal,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { removalGrantNotice } from "@/components/admin/grant-notice";
import {
  RoleBadge,
  ROLE_DESCRIPTIONS,
  ROLES,
  type Role,
} from "@/components/admin/roles";
import { InvitesCard } from "@/components/admin/invites-card";
import { lastAdminReason } from "@/components/admin/last-holder";
import { MintedKeysWarning } from "@/components/admin/minted-keys-warning";
import { ModuleAccessControl } from "@/components/admin/module-access-control";
import { PasswordResetDialog } from "@/components/admin/password-reset-dialog";
import { RowActions } from "@/components/ui/row-actions";
import type {
  AdminUserRow,
  AdminUserListResult,
  AssignUserResponse,
  RevokeUserResult,
  FeatureFlag,
  TenantRow,
} from "@/lib/api/admin";
import { accessSummary, optionalModules } from "@/lib/admin/module-access";
import {
  userOptions,
  tenantOptions,
  tenantFieldMode,
} from "@/lib/admin/assign-options";
import { showTenantChrome, useTenancy } from "@/lib/tenancy";
import { PageShell } from "@/components/shell/page-shell";
import { Term } from "@/components/help/term";
import { upstreamErrorMessage } from "@/lib/api/_shared";

const UUID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export default function UsersPage() {
  const queryClient = useQueryClient();

  // Assign dialog state.
  const [assignOpen, setAssignOpen] = useState(false);
  const [selfAssign, setSelfAssign] = useState(false);
  const [assignUserID, setAssignUserID] = useState("");
  const [assignTenantID, setAssignTenantID] = useState("");
  const [assignRoles, setAssignRoles] = useState<Role[]>([]);
  const [assignError, setAssignError] = useState<string | null>(null);
  const [reauthNotice, setReauthNotice] = useState<AssignUserResponse | null>(
    null,
  );

  const [resetTarget, setResetTarget] = useState<AdminUserRow | null>(null);

  // Revoke confirm state.
  const [revokeTarget, setRevokeTarget] = useState<AdminUserRow | null>(null);
  const [revokeError, setRevokeError] = useState<string | null>(null);
  const [removeMembership, setRemoveMembership] = useState(false);
  // #3288: what the last removal or restore did to a super admin grant.
  const [grantNotice, setGrantNotice] = useState<string | null>(null);

  const { data, isLoading, isError, error } = useQuery({
    queryKey: ["admin", "users"],
    queryFn: async (): Promise<AdminUserListResult> => {
      const res = await fetch("/api/admin/users", { cache: "no-store" });
      if (!res.ok) {
        throw new Error(await upstreamErrorMessage(res));
      }
      return (await res.json()) as AdminUserListResult;
    },
  });

  // #2172: the optional modules a member's access can grant, from the
  // server's registry via Admin › Features. Best-effort: on failure the
  // dialog lists none and "All modules" still saves.
  const { data: flags } = useQuery({
    queryKey: ["admin", "features"],
    queryFn: async (): Promise<FeatureFlag[]> => {
      const res = await fetch("/api/admin/features", { cache: "no-store" });
      if (!res.ok) return [];
      const body = (await res.json()) as { items?: FeatureFlag[] };
      return body.items ?? [];
    },
  });
  const modules = optionalModules(flags ?? []);

  // The session tenant — used as the revoke tenant_id fallback for the
  // within-tenant (tenant-admin) list shape, whose rows carry no
  // tenant_id. A failure leaves it undefined: the within-tenant revoke
  // button is disabled (see below), and an assign dialog that needs it
  // shows the error with a retry (#3461).
  const {
    data: me,
    error: meError,
    errorUpdateCount: meErrorCount,
    dataUpdatedAt: meUpdatedAt,
    isFetching: meFetching,
    refetch: refetchMe,
  } = useQuery({
    queryKey: ["me", "session-tenant"],
    queryFn: async (): Promise<{ tenant_id?: string; user_id?: string }> => {
      const res = await fetch("/api/me", { cache: "no-store" });
      if (!res.ok) {
        throw new Error(await upstreamErrorMessage(res));
      }
      return (await res.json()) as { tenant_id?: string; user_id?: string };
    },
  });
  // The query's error arrives only after the client's own retry, and reaches
  // whichever page is mounted then. A refetch with no earlier data clears it,
  // which would take the retry button (and the focus on it) away while it
  // runs, so the last message is held here. It counts only while the query
  // has an error on record: a tenant switch resets the query, and the old
  // tenant's failure goes with it.
  const [lastMeFailure, setLastMeFailure] = useState<string | null>(null);
  if (meError && meError.message !== lastMeFailure) {
    setLastMeFailure(meError.message);
  }

  const crossTenant = data?.cross_tenant ?? false;
  const items = data?.items ?? [];
  // #1764: with one tenant on the install, tenant chrome is hidden — no
  // Tenant column, no super-admin banner or self-assign, and the assign
  // dialog has no tenant field (the user lands in the sole tenant).
  const singleTenant = !showTenantChrome(useTenancy());

  // AC-2 / AC-4: the cross-tenant tenant list is super_admin-only. Gate the
  // fetch on `crossTenant` so a tenant-admin's browser never receives the
  // other-tenant names (closes STRIDE-I at the fetch boundary — decisions
  // log D3). No second authority probe — `crossTenant` is the existing
  // signal (P0-527-2).
  const { data: tenantsData } = useQuery({
    queryKey: ["admin", "tenants"],
    enabled: crossTenant,
    queryFn: async (): Promise<TenantRow[]> => {
      const res = await fetch("/api/admin/tenants", { cache: "no-store" });
      if (!res.ok) {
        throw new Error(await upstreamErrorMessage(res));
      }
      const body = (await res.json()) as { items?: TenantRow[] };
      return body.items ?? [];
    },
  });

  // AC-1: user options come from the ALREADY-LOADED list — no second fetch.
  const userOpts = userOptions(items);
  // AC-2/AC-4: tenant options only exist for a super_admin (the gated query).
  const tenantOpts = tenantOptions(tenantsData ?? []);
  // AC-3: pinned (tenant-admin) vs chooser (super_admin) — driven by the
  // existing cross_tenant signal + the already-fetched session tenant.
  const tenantMode = tenantFieldMode({
    crossTenant,
    sessionTenantId: me?.tenant_id,
    singleTenant,
    tenantIds: tenantOpts.map((o) => o.value),
  });
  // The tenant the assignment posts. Only the chooser has state; a sole or
  // pinned tenant is read from the mode at render time, because the session
  // tenant can resolve after the dialog opens (#3458).
  const assignTenant =
    tenantMode.kind === "chooser"
      ? assignTenantID.trim()
      : tenantMode.kind === "unresolved"
        ? ""
        : tenantMode.tenantId;

  // resolveRevokeTenant picks the row's tenant_id (cross-tenant shape) or
  // falls back to the session tenant (within-tenant shape).
  function resolveRevokeTenant(row: AdminUserRow): string | undefined {
    return row.tenant_id ?? me?.tenant_id;
  }

  const assignMutation = useMutation({
    mutationFn: async (req: {
      user_id?: string;
      tenant_id: string;
      roles: string[];
      self_assign: boolean;
    }) => {
      const res = await fetch("/api/admin/users", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(req),
      });
      if (!res.ok) {
        throw new Error(await upstreamErrorMessage(res));
      }
      return (await res.json()) as AssignUserResponse;
    },
    onSuccess: async (out, vars) => {
      setAssignOpen(false);
      setAssignUserID("");
      setAssignTenantID("");
      setAssignRoles([]);
      setAssignError(null);
      await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
      // AC-4: after a self-assign, the new tenant is NOT yet in the
      // caller's available_tenants until a fresh token is minted. Surface
      // the re-auth requirement (P0-479-3: no auto-switch).
      if (vars.self_assign) {
        setReauthNotice(out);
      }
      setGrantNotice(
        out.super_admin_grant === "restored"
          ? "This account holds a super admin grant. Re-adding it made the grant active again."
          : out.super_admin_grant === "held_no_sign_in"
            ? "This account holds a super admin grant. It was re-added, but it still can\u2019t sign in."
            : out.super_admin_grant === "not_restored"
              ? "Removing this account\u2019s membership had ended its super admin grant. Re-adding it did not bring the grant back."
              : null,
      );
    },
    onError: (err: Error) => {
      setAssignError(err.message);
    },
  });

  const revokeMutation = useMutation({
    mutationFn: async (req: {
      user_id: string;
      tenant_id: string;
      remove_membership: boolean;
    }) => {
      const res = await fetch("/api/admin/users/revoke", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(req),
      });
      if (!res.ok) {
        throw new Error(await upstreamErrorMessage(res));
      }
      return (await res.json()) as RevokeUserResult;
    },
    onSuccess: async (out) => {
      setGrantNotice(removalGrantNotice(out.super_admin_grant));
      setRevokeTarget(null);
      setRevokeError(null);
      await queryClient.invalidateQueries({ queryKey: ["admin", "users"] });
    },
    onError: (err: Error) => {
      setRevokeError(err.message);
    },
  });

  function openAssign(opts: { self?: boolean; userID?: string }) {
    setSelfAssign(opts.self === true);
    setAssignUserID(opts.userID ?? "");
    setAssignTenantID("");
    setAssignRoles([]);
    setAssignError(null);
    setAssignOpen(true);
  }

  function toggleRole(role: Role, checked: boolean) {
    setAssignRoles((prev) =>
      checked ? [...new Set([...prev, role])] : prev.filter((r) => r !== role),
    );
  }

  function clientValidateAssign(): string | null {
    if (tenantMode.kind === "unresolved") {
      return "your session tenant is still resolving — reload and retry";
    }
    if (assignTenant === "") return "select a tenant";
    if (!UUID_PATTERN.test(assignTenant)) {
      return "tenant_id must be a UUID";
    }
    if (assignRoles.length === 0) return "select at least one role";
    if (!selfAssign) {
      if (assignUserID.trim() === "") return "select a user";
      if (!UUID_PATTERN.test(assignUserID.trim())) {
        return "user_id must be a UUID";
      }
    }
    return null;
  }

  const assignErrorId = assignError ? "assign-user-error" : undefined;

  // Why the dialog has no session tenant to post: the lookup failed, or it
  // answered without one.
  const sessionTenantFailure =
    tenantMode.kind === "unresolved"
      ? meError?.message ??
        (me && !me.tenant_id
          ? "the response named no tenant"
          : meErrorCount > 0
            ? lastMeFailure
            : null)
      : null;

  return (
    <PageShell
      title="Users"
      data-testid="admin-users-page"
      subtitle={
        <>
          User accounts with their <Term id="tenant">tenant</Term> memberships
          and RBAC <Term id="role">roles</Term>. Roles are the coarse
          authorization signal; ABAC predicates layer over them per scope.
        </>
      }
      actions={
        <>
          <Button data-testid="open-assign-user" onClick={() => openAssign({})}>
            {singleTenant ? "Add user" : "Assign user to tenant"}
          </Button>
          {/* AC-4 / P0-479-2: self-assign is a cross-tenant action — only a
              super_admin (cross-tenant response shape) sees it. */}
          {crossTenant && !singleTenant ? (
            <Button
              variant="secondary"
              data-testid="open-self-assign"
              onClick={() => openAssign({ self: true })}
            >
              Add me to a tenant
            </Button>
          ) : null}
        </>
      }
    >
      {grantNotice ? (
        <Alert data-testid="super-admin-grant-notice" aria-live="polite">
          <AlertTitle>Super admin grant</AlertTitle>
          <AlertDescription>{grantNotice}</AlertDescription>
        </Alert>
      ) : null}

      {singleTenant ? null : (
        <Alert data-testid="users-tenancy-banner">
          <AlertTitle>
            {crossTenant
              ? "Cross-tenant view (super admin)"
              : "Tenant-scoped view"}
          </AlertTitle>
          <AlertDescription>
            {crossTenant ? (
              <>
                You are a super admin: this list spans every tenant, and you can
                assign any identity (including yourself) to any tenant. The
                server is the authority — actions you are not permitted to take
                are rejected with a clear error.
              </>
            ) : (
              <>
                This list is scoped to your tenant. Assignment is limited to
                your own tenant. Cross-tenant management requires super admin.
              </>
            )}
          </AlertDescription>
        </Alert>
      )}

      <Card>
        <CardHeader>
          <CardTitle>Users</CardTitle>
          <CardDescription>
            {crossTenant
              ? "One row per user-in-tenant membership across the platform."
              : "Users in your tenant, with their roles."}
          </CardDescription>
        </CardHeader>
        <CardContent>
          {isLoading ? (
            <div className="text-sm text-muted-foreground">Loading…</div>
          ) : isError ? (
            <Alert variant="destructive" data-testid="users-load-error">
              <AlertTitle>Could not load users</AlertTitle>
              <AlertDescription>
                {(error as Error)?.message ??
                  "The list endpoint returned an error."}
              </AlertDescription>
            </Alert>
          ) : items.length === 0 ? (
            <div className="rounded-lg border border-dashed p-12 text-center text-sm text-muted-foreground">
              No users to show. Invite a person below, provision users via{" "}
              <code>atlas-cli users create-local</code> or the SSO callback,
              then assign them to a tenant.
            </div>
          ) : (
            <Table data-testid="users-table">
              <TableHeader>
                <TableRow>
                  <TableHead>User</TableHead>
                  {crossTenant && !singleTenant ? (
                    <TableHead>Tenant</TableHead>
                  ) : null}
                  <TableHead>Status</TableHead>
                  <TableHead>Roles</TableHead>
                  <TableHead>Module access</TableHead>
                  <TableHead className="text-right">Actions</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((u) => (
                  <TableRow
                    key={`${u.tenant_id ?? "t"}-${u.id}`}
                    data-testid={`user-row-${u.id}`}
                  >
                    <TableCell>
                      <div className="font-medium">{u.display_name || "—"}</div>
                      <div className="text-xs text-muted-foreground">
                        {u.email}
                      </div>
                      <div className="font-mono text-[10px] text-muted-foreground">
                        {u.id}
                      </div>
                    </TableCell>
                    {crossTenant && !singleTenant ? (
                      <TableCell>
                        <code className="font-mono text-xs">{u.tenant_id}</code>
                      </TableCell>
                    ) : null}
                    <TableCell>
                      <Badge
                        variant={
                          u.status === "active" ? "secondary" : "outline"
                        }
                      >
                        {u.status}
                      </Badge>
                    </TableCell>
                    <TableCell>
                      <div className="flex flex-wrap gap-1">
                        {u.roles.length === 0 ? (
                          <span className="text-xs text-muted-foreground">
                            none
                          </span>
                        ) : (
                          u.roles.map((r) =>
                            (ROLES as readonly string[]).includes(r) ? (
                              <RoleBadge key={r} role={r as Role} />
                            ) : (
                              <Badge
                                key={r}
                                variant="outline"
                                className="font-mono text-[10px]"
                              >
                                {r}
                              </Badge>
                            ),
                          )
                        )}
                      </div>
                    </TableCell>
                    {/* #2172: module access, next to the role. It is set
                        from inside the member's tenant, so a super-admin's
                        cross-tenant rows in another tenant show it only. */}
                    <TableCell>
                      {u.tenant_id && u.tenant_id !== me?.tenant_id ? (
                        <span
                          className="text-xs text-muted-foreground"
                          data-testid={`module-access-${u.id}`}
                        >
                          {accessSummary(u.module_access, modules)}
                        </span>
                      ) : (
                        <ModuleAccessControl
                          userID={u.id}
                          userLabel={u.display_name || u.email}
                          roles={u.roles}
                          access={u.module_access}
                          modules={modules}
                        />
                      )}
                    </TableCell>
                    <TableCell className="text-right">
                      {/* #2090: Revoke roles opens the confirm dialog
                          below. It is withheld, with the reason, from a
                          tenant's only active admin. */}
                      <RowActions
                        label={`Actions for ${u.display_name || u.email}`}
                        data-testid={`user-actions-${u.id}`}
                        items={[
                          {
                            id: "revoke",
                            label: "Revoke roles",
                            disabledReason: lastAdminReason(
                              u,
                              items,
                              !data?.next_cursor,
                            ),
                            onSelect: () => {
                              setRevokeError(null);
                              setRemoveMembership(false);
                              setRevokeTarget(u);
                            },
                            "data-testid": `revoke-user-${u.id}`,
                          },
                          // #3226: only local accounts in this tenant, and
                          // never yourself (Settings asks for the current
                          // password).
                          ...(u.has_local_password &&
                          u.status === "active" &&
                          (!u.tenant_id || u.tenant_id === me?.tenant_id) &&
                          u.id !== me?.user_id
                            ? [
                                {
                                  id: "reset-password",
                                  label: "Reset password",
                                  onSelect: () => setResetTarget(u),
                                  "data-testid": `reset-password-${u.id}`,
                                },
                              ]
                            : []),
                        ]}
                      />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {/* #3225: invite a person who has no account yet. */}
      <InvitesCard />

      {/* AC-1: the slice-060 role-permission matrix is retained as the
          canonical role reference. */}
      <Card>
        <CardHeader>
          <CardTitle>Role-permission matrix</CardTitle>
          <CardDescription>
            What each of the five roles can do. Finer rules can narrow a role
            further.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-32">Role</TableHead>
                <TableHead className="w-64">One-line description</TableHead>
                <TableHead>Coarse permissions</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {ROLES.map((role) => (
                <TableRow key={role}>
                  <TableCell>
                    <RoleBadge role={role} />
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {ROLE_DESCRIPTIONS[role].oneLine}
                  </TableCell>
                  <TableCell className="text-xs">
                    <ul className="list-disc space-y-0.5 pl-4">
                      {ROLE_DESCRIPTIONS[role].permissions.map((p) => (
                        <li key={p}>{p}</li>
                      ))}
                    </ul>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      {/* Assign dialog (AC-2 / AC-4). Shared by assign-other and self-assign;
          self-assign hides the user_id input and uses the caller's identity. */}
      <Dialog
        open={assignOpen}
        onOpenChange={(open) => {
          if (!open) {
            setAssignOpen(false);
            setAssignError(null);
          }
        }}
      >
        <DialogPortal>
          <DialogContent data-testid="assign-user-dialog">
            <DialogHeader>
              <DialogTitle>
                {selfAssign
                  ? "Add me to a tenant"
                  : singleTenant
                    ? "Add user"
                    : "Assign user to tenant"}
              </DialogTitle>
              <DialogDescription>
                {selfAssign
                  ? "Grant your own identity a membership + role(s) in a tenant. A re-login is required afterward before the tenant appears in your switcher."
                  : singleTenant
                    ? "Give a user role(s) in your organisation."
                    : "Grant a user a membership + role(s) in a tenant. The server enforces authority — cross-tenant assignment requires super admin."}
              </DialogDescription>
            </DialogHeader>
            <form
              className="space-y-4"
              onSubmit={(e) => {
                e.preventDefault();
                const v = clientValidateAssign();
                if (v) {
                  setAssignError(v);
                  return;
                }
                setAssignError(null);
                assignMutation.mutate({
                  tenant_id: assignTenant,
                  roles: assignRoles,
                  user_id: selfAssign ? undefined : assignUserID.trim(),
                  self_assign: selfAssign,
                });
              }}
            >
              {/* AC-1: user dropdown from the already-loaded list (no second
                  fetch). Hidden in self-assign mode (the caller is the
                  target). */}
              {!selfAssign ? (
                <div className="space-y-1">
                  <label
                    htmlFor="assign-user-id"
                    className="text-xs font-medium text-muted-foreground"
                  >
                    User
                  </label>
                  <Select
                    id="assign-user-id"
                    data-testid="assign-user-select"
                    value={assignUserID}
                    onChange={(e) => setAssignUserID(e.target.value)}
                    aria-describedby={assignErrorId}
                  >
                    <option value="" disabled>
                      Select a user…
                    </option>
                    {userOpts.map((o) => (
                      <option key={o.value} value={o.value}>
                        {o.label}
                      </option>
                    ))}
                  </Select>
                </div>
              ) : null}

              {/* AC-2/AC-3/AC-4: tenant field. Super_admin gets the populated
                  cross-tenant dropdown; a tenant-admin's tenant is PINNED to
                  their session tenant (read-only, NOT a chooser — P0-527-1 /
                  P0-479-2). */}
              {/* #1764: one tenant on the install — no tenant field; the
                  user lands in the sole tenant. */}
              {tenantMode.kind === "sole" ? null : (
                <div className="space-y-1">
                  {/* The error state has no field for a label to name. */}
                  {sessionTenantFailure ? (
                    <span className="text-xs font-medium text-muted-foreground">
                      Tenant
                    </span>
                  ) : (
                    <label
                      htmlFor="assign-tenant-id"
                      className="text-xs font-medium text-muted-foreground"
                    >
                      Tenant
                    </label>
                  )}
                  {tenantMode.kind === "chooser" ? (
                    <Select
                      id="assign-tenant-id"
                      data-testid="assign-tenant-select"
                      value={assignTenantID}
                      onChange={(e) => setAssignTenantID(e.target.value)}
                      aria-describedby={assignErrorId}
                    >
                      <option value="" disabled>
                        Select a tenant…
                      </option>
                      {tenantOpts.map((o) => (
                        <option key={o.value} value={o.value}>
                          {o.label}
                        </option>
                      ))}
                    </Select>
                  ) : tenantMode.kind === "pinned" ? (
                    <Input
                      id="assign-tenant-id"
                      data-testid="assign-tenant-pinned"
                      value={tenantMode.tenantId}
                      readOnly
                      aria-readonly="true"
                      spellCheck={false}
                      className="font-mono text-xs text-muted-foreground"
                    />
                  ) : sessionTenantFailure ? (
                    <div
                      data-testid="assign-tenant-error"
                      className="flex flex-wrap items-center gap-2 text-xs text-destructive"
                    >
                      {/* A new node for each settled lookup, so a failure
                          with the same text is announced again. The button
                          stays outside it and keeps the focus. */}
                      <span key={`${meErrorCount}-${meUpdatedAt}`} role="alert">
                        Could not look up your session tenant:{" "}
                        {sessionTenantFailure}
                      </span>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        data-testid="assign-tenant-retry"
                        disabled={meFetching}
                        focusableWhenDisabled
                        className="aria-disabled:opacity-50"
                        onClick={() => void refetchMe()}
                      >
                        Try again
                      </Button>
                    </div>
                  ) : (
                    <Input
                      id="assign-tenant-id"
                      data-testid="assign-tenant-unresolved"
                      value=""
                      readOnly
                      aria-readonly="true"
                      placeholder="resolving your session tenant…"
                    />
                  )}
                  {tenantMode.kind === "pinned" ? (
                    <p className="text-[11px] text-muted-foreground">
                      Pinned to your tenant. Cross-tenant assignment requires
                      super admin.
                    </p>
                  ) : null}
                </div>
              )}
              <fieldset className="space-y-2" aria-describedby={assignErrorId}>
                <legend className="text-xs font-medium text-muted-foreground">
                  Roles (select one or more)
                </legend>
                {ROLES.map((role) => {
                  const checked = assignRoles.includes(role);
                  return (
                    <div key={role} className="flex items-center gap-2">
                      <Checkbox
                        id={`assign-role-${role}`}
                        data-testid={`assign-role-${role}`}
                        checked={checked}
                        onCheckedChange={(c) => toggleRole(role, c === true)}
                      />
                      <label
                        htmlFor={`assign-role-${role}`}
                        className="text-sm text-foreground"
                      >
                        <code className="text-xs">{role}</code>{" "}
                        <span className="text-muted-foreground">
                          — {ROLE_DESCRIPTIONS[role].oneLine}
                        </span>
                      </label>
                    </div>
                  );
                })}
              </fieldset>
              {assignError ? (
                <Alert
                  variant="destructive"
                  id="assign-user-error"
                  aria-live="polite"
                >
                  <AlertTitle>Assignment failed</AlertTitle>
                  <AlertDescription data-testid="assign-user-error">
                    {assignError}
                  </AlertDescription>
                </Alert>
              ) : null}
              <DialogFooter>
                <Button
                  type="button"
                  variant="ghost"
                  onClick={() => {
                    setAssignOpen(false);
                    setAssignError(null);
                  }}
                >
                  Cancel
                </Button>
                <Button
                  type="submit"
                  data-testid="assign-user-submit"
                  disabled={
                    assignMutation.isPending || tenantMode.kind === "unresolved"
                  }
                >
                  {assignMutation.isPending
                    ? "Assigning…"
                    : selfAssign
                      ? "Add me"
                      : "Assign"}
                </Button>
              </DialogFooter>
            </form>
          </DialogContent>
        </DialogPortal>
      </Dialog>

      {/* AC-4 re-auth notice (self-assign success). P0-479-3: we do NOT
          auto-switch; we explain the re-login requirement and link to it. */}
      <Dialog
        open={reauthNotice !== null}
        onOpenChange={(open) => {
          if (!open) setReauthNotice(null);
        }}
      >
        <DialogPortal>
          <DialogContent data-testid="reauth-notice">
            <DialogHeader>
              <DialogTitle>You&rsquo;ve been added to the tenant</DialogTitle>
              <DialogDescription>
                Your membership + role(s) are saved. One more step before the
                tenant shows up in your switcher.
              </DialogDescription>
            </DialogHeader>
            <div className="space-y-3 text-sm">
              <p>
                Your current session token was minted before this membership
                existed, so the new tenant is not yet in your{" "}
                <code>available_tenants</code>. Sign out and sign back in to
                mint a fresh token; the tenant will then appear in the switcher
                and you can switch into it.
              </p>
              {reauthNotice ? (
                <p className="text-muted-foreground">
                  Tenant{" "}
                  <code
                    className="font-mono text-xs"
                    data-testid="reauth-tenant-id"
                  >
                    {reauthNotice.tenant_id}
                  </code>{" "}
                  · roles{" "}
                  <code className="font-mono text-xs">
                    {reauthNotice.roles.join(", ")}
                  </code>
                </p>
              ) : null}
            </div>
            <DialogFooter>
              <Button variant="ghost" onClick={() => setReauthNotice(null)}>
                Later
              </Button>
              <a
                href="/login?from=/admin/users"
                data-testid="reauth-relogin-link"
                className={buttonVariants()}
              >
                Sign out &amp; sign back in
              </a>
            </DialogFooter>
          </DialogContent>
        </DialogPortal>
      </Dialog>

      {resetTarget ? (
        <PasswordResetDialog
          key={resetTarget.id}
          userID={resetTarget.id}
          email={resetTarget.email}
          onClose={() => setResetTarget(null)}
        />
      ) : null}

      {/* Revoke confirm (AC-3). */}
      <Dialog
        open={revokeTarget !== null}
        onOpenChange={(open) => {
          if (!open) {
            setRevokeTarget(null);
            setRevokeError(null);
          }
        }}
      >
        <DialogPortal>
          <DialogContent data-testid="revoke-confirm-dialog">
            <DialogHeader>
              <DialogTitle>
                {removeMembership ? "Remove membership" : "Revoke roles"}
              </DialogTitle>
              <DialogDescription>
                {removeMembership
                  ? "Remove all of this user\u2019s roles and disable their account in this tenant. Their sessions and personal API keys here are revoked, and a super admin grant on this account ends. Only a super admin can grant it again."
                  : "Remove all of this user\u2019s roles in this tenant. The membership row is kept (the user can be re-assigned)."}{" "}
                This action is audit-logged server-side.
              </DialogDescription>
            </DialogHeader>
            {revokeTarget ? (
              <div className="space-y-2 text-sm">
                <div>
                  <span className="font-medium">User:</span>{" "}
                  {revokeTarget.display_name || revokeTarget.email}
                </div>
                <div className="font-mono text-xs text-muted-foreground">
                  {revokeTarget.id}
                </div>
                {revokeTarget.tenant_id && !singleTenant ? (
                  <div>
                    <span className="font-medium">Tenant:</span>{" "}
                    <code className="font-mono text-xs">
                      {revokeTarget.tenant_id}
                    </code>
                  </div>
                ) : null}
                <div className="flex items-center gap-2">
                  <Checkbox
                    id="revoke-remove-membership"
                    data-testid="revoke-remove-membership"
                    checked={removeMembership}
                    onCheckedChange={(c) => setRemoveMembership(c === true)}
                  />
                  <label htmlFor="revoke-remove-membership">
                    Also remove their membership
                  </label>
                </div>
                {/* #1953: the user's still-live minted keys. Informational;
                    revoking roles never revokes them. */}
                <MintedKeysWarning
                  userId={revokeTarget.id}
                  userTenantId={revokeTarget.tenant_id}
                  sessionTenantId={me?.tenant_id}
                />
              </div>
            ) : null}
            {revokeError ? (
              <Alert
                variant="destructive"
                id="revoke-user-error"
                aria-live="polite"
              >
                <AlertTitle>Revoke failed</AlertTitle>
                <AlertDescription data-testid="revoke-user-error">
                  {revokeError}
                </AlertDescription>
              </Alert>
            ) : null}
            <DialogFooter>
              <Button
                variant="ghost"
                onClick={() => {
                  setRevokeTarget(null);
                  setRevokeError(null);
                }}
              >
                Cancel
              </Button>
              <Button
                variant="destructive"
                data-testid="revoke-confirm-submit"
                disabled={
                  revokeMutation.isPending ||
                  !revokeTarget ||
                  !resolveRevokeTenant(revokeTarget)
                }
                onClick={() => {
                  if (!revokeTarget) return;
                  const tenant = resolveRevokeTenant(revokeTarget);
                  if (!tenant) {
                    setRevokeError(
                      "Cannot resolve the tenant for this revoke. Reload and retry.",
                    );
                    return;
                  }
                  revokeMutation.mutate({
                    user_id: revokeTarget.id,
                    tenant_id: tenant,
                    remove_membership: removeMembership,
                  });
                }}
              >
                {revokeMutation.isPending
                  ? "Revoking…"
                  : removeMembership
                    ? "Remove membership"
                    : "Revoke roles"}
              </Button>
            </DialogFooter>
          </DialogContent>
        </DialogPortal>
      </Dialog>
    </PageShell>
  );
}
