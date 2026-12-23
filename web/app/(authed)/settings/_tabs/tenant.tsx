"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";

import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { showTenantChrome, useTenancy } from "@/lib/tenancy";

import {
  GATE_MODE_OPTIONS,
  GateMode,
  describeGateMode,
  isGateMode,
} from "../gate-mode";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import { invalidateApprovals } from "@/lib/api/approvals";
import { currentTenantEpoch } from "@/lib/tenant-cache";

// --- Section 1.5: Tenant (admin/super_admin only) -------------------------
//
// Slice 144: rename-tenant flow. Admins see a tenant-name input field
// + Save button. Renders only when the caller holds the admin role on
// the CURRENT tenant or is a super-admin (#2443: the page's
// is_tenant_admin read, plus an upstream-enforced 403 from the platform). The
// platform's authority gate is the canonical guard; the
// hide-when-not-admin is UX-only and not load-bearing.
//
// The section reads the current tenant via `GET /v1/me/tenants` (the
// slice 192 BFF route already shipped) and PATCHes via the slice 144
// BFF route `/api/tenants/[id]`. Errors map 1:1 to the wire response:
// 409 (duplicate name) renders an inline conflict notice; 400 renders
// the upstream error message.

type MeTenantRow = {
  id: string;
  name: string;
  current: boolean;
};

type MeTenantsResponse = {
  tenants: MeTenantRow[];
};

async function fetchMyTenants(): Promise<MeTenantsResponse> {
  const res = await fetch(`/api/me/tenants`, { cache: "no-store" });
  if (!res.ok) {
    throw new Error(`list my tenants: ${res.status}`);
  }
  return (await res.json()) as MeTenantsResponse;
}

async function patchTenantName(
  id: string,
  name: string,
): Promise<{ tenant: { name: string } }> {
  const res = await fetch(`/api/tenants/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name }),
  });
  if (!res.ok) {
    const err = new Error(
      await upstreamErrorMessage(res, `rename tenant: ${res.status}`),
    ) as Error & {
      status?: number;
    };
    err.status = res.status;
    throw err;
  }
  return (await res.json()) as { tenant: { name: string } };
}

export function TenantSection() {
  const qc = useQueryClient();
  // #1764: on a single-tenant install the tenant is "your organisation"
  // and its ID is not shown. Two or more tenants: as before.
  const multiTenant = showTenantChrome(useTenancy());
  const noun = multiTenant ? "tenant" : "organisation";
  const tenantsQuery = useQuery({
    queryKey: ["settings-my-tenants"],
    queryFn: fetchMyTenants,
  });
  const currentTenant = tenantsQuery.data?.tenants.find((t) => t.current);
  const [draft, setDraft] = useState<string>("");
  const [conflict, setConflict] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);

  // Seed the draft from the loaded current tenant exactly once after
  // the query resolves. The draft is intentionally allowed to diverge
  // from `currentTenant.name` afterwards so the user can edit without
  // a re-fetch resetting their input. Same post-mount-sync pattern as
  // AppearanceSelector (slice 170 D1) — syncing from a non-React
  // state source (TanStack Query cache) into local component state
  // is the canonical case for the disabled rule.
  useEffect(() => {
    if (currentTenant && draft === "") {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setDraft(currentTenant.name);
    }
  }, [currentTenant, draft]);

  const renameMut = useMutation({
    mutationFn: (next: string) =>
      patchTenantName(currentTenant?.id ?? "", next),
    onSuccess: (resp) => {
      setConflict(null);
      setSuccess(`Renamed to "${resp.tenant.name}".`);
      qc.invalidateQueries({ queryKey: ["settings-my-tenants"] });
      // Also invalidate the slice 192 switcher cache.
      qc.invalidateQueries({ queryKey: ["tenant-switcher"] });
    },
    onError: (err: Error & { status?: number }) => {
      setSuccess(null);
      if (err.status === 409) {
        setConflict(
          `Another ${noun} already uses that name. Pick a different one.`,
        );
      } else if (err.status === 403) {
        setConflict(`You do not have permission to rename this ${noun}.`);
      } else {
        setConflict(err.message);
      }
    },
  });

  const disabled =
    !currentTenant ||
    renameMut.isPending ||
    draft.trim() === "" ||
    draft.trim() === currentTenant?.name;

  // #3210: an approval refusal links to /settings#tenant. This section
  // mounts after the admin check resolves, too late for the browser's own
  // hash scroll.
  useEffect(() => {
    if (window.location.hash === "#tenant") {
      document.getElementById("tenant")?.scrollIntoView();
    }
  }, []);

  return (
    <Card id="tenant" data-testid="settings-section-tenant">
      <CardHeader>
        <CardTitle data-testid="settings-tenant-title">
          {multiTenant ? "Tenant" : "Organisation"}
        </CardTitle>
        <CardDescription>
          {multiTenant
            ? "Rename your current tenant. The new name shows up immediately in the tenant switcher for everyone on this tenant."
            : "Your organisation's name and the settings that apply to everyone in it."}
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        {tenantsQuery.isLoading ? (
          <Skeleton className="h-10 w-full" />
        ) : tenantsQuery.error ? (
          <Alert variant="destructive">
            <AlertTitle>Could not load {noun}</AlertTitle>
            <AlertDescription>
              {(tenantsQuery.error as Error).message}
            </AlertDescription>
          </Alert>
        ) : !currentTenant ? (
          <Alert>
            <AlertTitle>No current tenant</AlertTitle>
            <AlertDescription>
              You are not currently scoped to a tenant. Sign back in or pick a
              tenant from the switcher first.
            </AlertDescription>
          </Alert>
        ) : (
          <>
            <dl className="grid grid-cols-3 gap-x-4 gap-y-3 text-sm">
              {multiTenant ? (
                <>
                  <dt className="text-muted-foreground">Tenant ID</dt>
                  <dd
                    className="col-span-2 font-mono text-xs text-foreground"
                    data-testid="settings-tenant-id"
                  >
                    {currentTenant.id}
                  </dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">Name</dt>
              <dd className="col-span-2">
                <Input
                  value={draft}
                  onChange={(e) => {
                    setDraft(e.target.value);
                    setConflict(null);
                    setSuccess(null);
                  }}
                  maxLength={64}
                  aria-label={multiTenant ? "Tenant name" : "Organisation name"}
                  data-testid="settings-tenant-name-input"
                />
              </dd>
            </dl>
            <div className="flex items-center gap-3">
              <Button
                type="button"
                onClick={() => renameMut.mutate(draft.trim())}
                disabled={disabled}
                data-testid="settings-tenant-save-btn"
              >
                {renameMut.isPending ? "Saving…" : "Save name"}
              </Button>
              <p className="text-xs text-muted-foreground">
                Up to 64 bytes. Names are case-insensitive unique across the
                deployment.
              </p>
            </div>
            {conflict ? (
              <Alert variant="destructive">
                <AlertDescription data-testid="settings-tenant-error">
                  {conflict}
                </AlertDescription>
              </Alert>
            ) : null}
            {success ? (
              <Alert>
                <AlertDescription data-testid="settings-tenant-success">
                  {success}
                </AlertDescription>
              </Alert>
            ) : null}
            <GatePolicyControl tenantId={currentTenant.id} noun={noun} />
            <RiskReviewCadenceControl tenantId={currentTenant.id} noun={noun} />
            <VendorInitialReviewControl
              tenantId={currentTenant.id}
              noun={noun}
            />
            <SelfApprovalControl tenantId={currentTenant.id} noun={noun} />
          </>
        )}
      </CardContent>
    </Card>
  );
}

// A tenant setting whose value shown is always the server's: it is read on
// every mount from `GET /api/tenants/[id]` and written with PATCH on the same
// route (admin or super_admin upstream). An unread value is unknown, never a
// default.
function useStoredTenantSetting<T extends string | boolean>({
  tenantId,
  field,
  label,
  isValue,
  onWrite,
}: {
  tenantId: string;
  field: "bundle_gate_mode" | "allow_self_approval";
  label: string;
  isValue: (v: unknown) => v is T;
  onWrite?: () => void;
}) {
  const qc = useQueryClient();
  const queryKey = ["tenant", tenantId, field];

  async function request(init: RequestInit): Promise<T> {
    const res = await fetch(`/api/tenants/${encodeURIComponent(tenantId)}`, {
      cache: "no-store",
      ...init,
    });
    if (!res.ok) {
      throw new Error(
        await upstreamErrorMessage(res, `${label}: ${res.status}`),
      );
    }
    const json = (await res.json()) as { tenant?: Record<string, unknown> };
    const value = json.tenant?.[field];
    if (!isValue(value)) throw new Error(`${label}: malformed response`);
    return value;
  }

  // null: the control has no unsaved edit.
  const [edited, setEdited] = useState<T | null>(null);
  const current = useQuery({
    queryKey,
    queryFn: ({ signal }) => request({ signal }),
    staleTime: 0,
    // Another admin may have changed it. A read hides the control, so don't
    // start one under an unsaved edit.
    refetchOnWindowFocus: () => edited === null,
  });

  const mut = useMutation({
    mutationFn: (next: T) =>
      request({
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ [field]: next }),
      }),
    onSuccess: async (value) => {
      // A read that started before the save must not put the old value back.
      const epoch = currentTenantEpoch(qc);
      await qc.cancelQueries({ queryKey });
      // #2768: the tenant switched while that waited.
      if (currentTenantEpoch(qc) !== epoch) return;
      qc.setQueryData(queryKey, value);
      setEdited(null);
      onWrite?.();
    },
    // A failed save may still have been stored (a lost response), so drop
    // the cached value and read it again.
    onError: () => {
      setEdited(null);
      onWrite?.();
      return qc.resetQueries({ queryKey });
    },
  });

  // A cached value is not known until the read on this mount finishes, and a
  // failed refetch leaves the old one in the cache.
  const reading = current.fetchStatus !== "idle";
  const known = !reading && !current.isError && current.data !== undefined;

  // A read that brings a value other than the one saved here means someone
  // else wrote it since, so stop presenting it as this user's save. Reset
  // rather than compare at render: it must stay gone if they put it back.
  const { data: saved, reset: forgetSave } = mut;
  useEffect(() => {
    if (known && saved !== undefined && current.data !== saved) forgetSave();
  }, [known, saved, current.data, forgetSave]);

  return {
    reading,
    known,
    stored: current.data,
    value: edited ?? current.data,
    dirty: known && edited !== null && edited !== current.data,
    error: mut.error ?? current.error,
    mut,
    edit: (next: T) => {
      mut.reset();
      // Put back to the stored value, there is nothing left to save.
      setEdited(next === current.data ? null : next);
    },
  };
}

// Slice 613: per-tenant control-bundle gate-policy control. Lives inside the
// admin-gated TenantSection (the same admin/super_admin authority that gates
// the upstream PATCH).
function GatePolicyControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  const setting = useStoredTenantSetting<GateMode>({
    tenantId,
    field: "bundle_gate_mode",
    label: "gate policy",
    isValue: isGateMode,
  });
  const { mut, value, dirty } = setting;

  return (
    <div
      className="space-y-3 border-t border-border pt-4"
      data-testid="settings-tenant-gate-policy"
    >
      <div>
        <div className="text-sm font-medium text-foreground">
          Control-bundle upload gate
        </div>
        <p className="text-xs text-muted-foreground">
          Decides how the platform handles a control bundle whose tests fail or
          that ships no tests. Applies to every control-bundle upload in this{" "}
          {noun}. The default is <code>strict</code>.
        </p>
      </div>
      {setting.reading ? (
        <Skeleton
          className="h-8 w-48"
          data-testid="settings-tenant-gate-policy-loading"
        />
      ) : !setting.known || value === undefined ? (
        <p
          className="text-sm text-muted-foreground"
          data-testid="settings-tenant-gate-policy-unknown"
        >
          Current value unknown. Reload the page to read it again.
        </p>
      ) : (
        <>
          <select
            className="rounded-md border border-border bg-background px-2 py-1 text-sm focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-50"
            value={value}
            disabled={mut.isPending}
            onChange={(e) => {
              if (isGateMode(e.target.value)) setting.edit(e.target.value);
            }}
            data-testid="settings-tenant-gate-policy-select"
            aria-label="Control-bundle upload gate policy"
          >
            {GATE_MODE_OPTIONS.map((opt) => (
              <option key={opt.value} value={opt.value}>
                {opt.label}
              </option>
            ))}
          </select>
          <p
            className="text-xs text-muted-foreground"
            data-testid="settings-tenant-gate-policy-description"
          >
            {describeGateMode(value)}
          </p>
          <div className="flex items-center gap-3">
            <Button
              type="button"
              size="sm"
              onClick={() => mut.mutate(value)}
              disabled={!dirty || mut.isPending}
              data-testid="settings-tenant-gate-policy-save"
            >
              {mut.isPending ? "Saving…" : "Save gate policy"}
            </Button>
            {mut.isSuccess && !dirty ? (
              <span
                className="text-xs text-muted-foreground"
                data-testid="settings-tenant-gate-policy-saved"
              >
                Gate policy set to <code>{setting.stored}</code>.
              </span>
            ) : null}
          </div>
        </>
      )}
      {setting.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-gate-policy-error">
            {setting.error.message}
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}

// #2059: the organisation risk review cadence. A risk created without a
// review date is due this many days after creation; changing it affects new
// risks only. Reads the current value from `GET /api/risks/review-cadence`
// and writes through the same `PATCH /api/tenants/[id]` route as the name
// and gate policy (admin or super_admin upstream).
async function fetchRiskReviewCadence(): Promise<number> {
  const res = await fetch("/api/risks/review-cadence", { cache: "no-store" });
  if (!res.ok) throw new Error(`read risk review cadence: ${res.status}`);
  const body = (await res.json()) as { risk_review_cadence_days?: unknown };
  if (typeof body.risk_review_cadence_days !== "number") {
    throw new Error("read risk review cadence: malformed response");
  }
  return body.risk_review_cadence_days;
}

async function patchRiskReviewCadence(
  id: string,
  risk_review_cadence_days: number,
): Promise<number> {
  const res = await fetch(`/api/tenants/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ risk_review_cadence_days }),
  });
  if (!res.ok) {
    throw new Error(
      await upstreamErrorMessage(res, `set risk review cadence: ${res.status}`),
    );
  }
  const json = (await res.json()) as {
    tenant?: { risk_review_cadence_days?: unknown };
  };
  const days = json.tenant?.risk_review_cadence_days;
  return typeof days === "number" ? days : risk_review_cadence_days;
}

function RiskReviewCadenceControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  const qc = useQueryClient();
  const current = useQuery({
    queryKey: ["risks", "review-cadence"],
    queryFn: fetchRiskReviewCadence,
  });
  // null: the operator has not edited the field, so it shows the stored
  // cadence.
  const [edited, setEdited] = useState<string | null>(null);
  const draft =
    edited ?? (current.data === undefined ? "" : String(current.data));
  const [saved, setSaved] = useState(false);

  const mut = useMutation({
    mutationFn: (days: number) => patchRiskReviewCadence(tenantId, days),
    onSuccess: (days) => {
      qc.setQueryData(["risks", "review-cadence"], days);
      setEdited(null);
      setSaved(true);
    },
  });

  const days = Number(draft);
  const valid = Number.isInteger(days) && days >= 1 && days <= 3650;
  const dirty = current.data !== undefined && days !== current.data;

  return (
    <div
      className="space-y-3 border-t border-border pt-4"
      data-testid="settings-tenant-risk-review-cadence"
    >
      <div>
        <div className="text-sm font-medium text-foreground">
          Risk review cadence
        </div>
        <p className="text-xs text-muted-foreground">
          A new risk in this {noun} is due for review this many days after it is
          created, unless its creator picks another date. Changing the cadence
          does not move the review dates of existing risks.
        </p>
      </div>
      {current.isLoading ? (
        <Skeleton className="h-8 w-32" />
      ) : (
        <div className="flex items-center gap-3">
          <Input
            type="number"
            min={1}
            max={3650}
            className="w-28"
            value={draft}
            disabled={mut.isPending || current.isError}
            onChange={(e) => {
              setEdited(e.target.value);
              setSaved(false);
            }}
            aria-label="Risk review cadence in days"
            data-testid="settings-tenant-risk-review-cadence-input"
          />
          <span className="text-sm text-muted-foreground">days</span>
          <Button
            type="button"
            size="sm"
            onClick={() => {
              setSaved(false);
              mut.mutate(days);
            }}
            disabled={!valid || !dirty || mut.isPending}
            data-testid="settings-tenant-risk-review-cadence-save"
          >
            {mut.isPending ? "Saving…" : "Save cadence"}
          </Button>
          {saved && !dirty ? (
            <span
              className="text-xs text-muted-foreground"
              data-testid="settings-tenant-risk-review-cadence-saved"
            >
              New risks are due {current.data} days after creation.
            </span>
          ) : null}
        </div>
      )}
      {!valid && draft !== "" ? (
        <p className="text-xs text-destructive">
          Enter a whole number of days from 1 to 3650.
        </p>
      ) : null}
      {current.error || mut.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-risk-review-cadence-error">
            {((mut.error ?? current.error) as Error).message}
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}

// #2201: the organisation vendor initial-review window. A vendor that has
// never been reviewed is due for its first review this many days after it
// was created. Reads the current value from
// `GET /api/vendors/initial-review-window` and writes through the same
// `PATCH /api/tenants/[id]` route as the risk review cadence (admin or
// super_admin upstream; each change is audited).
async function fetchVendorInitialReviewDays(): Promise<number> {
  const res = await fetch("/api/vendors/initial-review-window", {
    cache: "no-store",
  });
  if (!res.ok) {
    throw new Error(`read vendor initial review window: ${res.status}`);
  }
  const body = (await res.json()) as { vendor_initial_review_days?: unknown };
  if (typeof body.vendor_initial_review_days !== "number") {
    throw new Error("read vendor initial review window: malformed response");
  }
  return body.vendor_initial_review_days;
}

async function patchVendorInitialReviewDays(
  id: string,
  vendor_initial_review_days: number,
): Promise<number> {
  const res = await fetch(`/api/tenants/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ vendor_initial_review_days }),
  });
  if (!res.ok) {
    throw new Error(
      await upstreamErrorMessage(
        res,
        `set vendor initial review window: ${res.status}`,
      ),
    );
  }
  const json = (await res.json()) as {
    tenant?: { vendor_initial_review_days?: unknown };
  };
  const days = json.tenant?.vendor_initial_review_days;
  return typeof days === "number" ? days : vendor_initial_review_days;
}

function VendorInitialReviewControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  const qc = useQueryClient();
  const current = useQuery({
    queryKey: ["vendors", "initial-review-window"],
    queryFn: fetchVendorInitialReviewDays,
  });
  // null: the operator has not edited the field, so it shows the stored
  // window.
  const [edited, setEdited] = useState<string | null>(null);
  const draft =
    edited ?? (current.data === undefined ? "" : String(current.data));
  const [saved, setSaved] = useState(false);

  const mut = useMutation({
    mutationFn: (days: number) => patchVendorInitialReviewDays(tenantId, days),
    onSuccess: (days) => {
      qc.setQueryData(["vendors", "initial-review-window"], days);
      setEdited(null);
      setSaved(true);
    },
  });

  const days = Number(draft);
  const valid = Number.isInteger(days) && days >= 1 && days <= 365;
  const dirty = current.data !== undefined && days !== current.data;

  return (
    <div
      className="space-y-3 border-t border-border pt-4"
      data-testid="settings-tenant-vendor-initial-review"
    >
      <div>
        <div className="text-sm font-medium text-foreground">
          Vendor first review window
        </div>
        <p className="text-xs text-muted-foreground">
          A vendor in this {noun} that has never been reviewed is due for its
          first review this many days after it is added, and is overdue only
          after that day. Changing the window moves the first review date of
          every vendor not yet reviewed.
        </p>
      </div>
      {current.isLoading ? (
        <Skeleton className="h-8 w-32" />
      ) : (
        <div className="flex items-center gap-3">
          <Input
            type="number"
            min={1}
            max={365}
            className="w-28"
            value={draft}
            disabled={mut.isPending || current.isError}
            onChange={(e) => {
              setEdited(e.target.value);
              setSaved(false);
            }}
            aria-label="Vendor first review window in days"
            data-testid="settings-tenant-vendor-initial-review-input"
          />
          <span className="text-sm text-muted-foreground">days</span>
          <Button
            type="button"
            size="sm"
            onClick={() => {
              setSaved(false);
              mut.mutate(days);
            }}
            disabled={!valid || !dirty || mut.isPending}
            data-testid="settings-tenant-vendor-initial-review-save"
          >
            {mut.isPending ? "Saving…" : "Save window"}
          </Button>
          {saved && !dirty ? (
            <span
              className="text-xs text-muted-foreground"
              data-testid="settings-tenant-vendor-initial-review-saved"
            >
              Unreviewed vendors are due {current.data} days after they are
              added.
            </span>
          ) : null}
        </div>
      )}
      {!valid && draft !== "" ? (
        <p className="text-xs text-destructive">
          Enter a whole number of days from 1 to 365.
        </p>
      ) : null}
      {current.error || mut.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-vendor-initial-review-error">
            {((mut.error ?? current.error) as Error).message}
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}

// #3210: Allow self-approval (ADR 0024).
function isBoolean(v: unknown): v is boolean {
  return typeof v === "boolean";
}

function SelfApprovalControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  const qc = useQueryClient();
  const setting = useStoredTenantSetting<boolean>({
    tenantId,
    field: "allow_self_approval",
    label: "self-approval setting",
    isValue: isBoolean,
    // The approvals inbox lists own requests only while this is on.
    onWrite: () => void invalidateApprovals(qc),
  });
  const { mut, value, dirty } = setting;

  return (
    <div
      className="space-y-3 border-t border-border pt-4"
      data-testid="settings-tenant-self-approval"
    >
      <div>
        <div className="text-sm font-medium text-foreground">Approvals</div>
        <p className="text-xs text-muted-foreground">
          An approval normally needs a second person. Allowing self-approval
          lets whoever requested a policy, framework scope, exception or risk
          acceptance in this {noun} approve it too. Such a record is marked{" "}
          <strong>Self-approved</strong>, and stays marked if you turn this off.
        </p>
      </div>
      {setting.reading ? (
        <Skeleton
          className="h-8 w-48"
          data-testid="settings-tenant-self-approval-loading"
        />
      ) : !setting.known || value === undefined ? (
        <p
          className="text-sm text-muted-foreground"
          data-testid="settings-tenant-self-approval-unknown"
        >
          Current value unknown. Reload the page to read it again.
        </p>
      ) : (
        <div className="flex items-center gap-3">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox
              checked={value}
              disabled={mut.isPending}
              onCheckedChange={(v) => setting.edit(v === true)}
              data-testid="settings-tenant-self-approval-checkbox"
            />
            Allow self-approval
          </label>
          <Button
            type="button"
            size="sm"
            onClick={() => mut.mutate(value)}
            disabled={!dirty || mut.isPending}
            data-testid="settings-tenant-self-approval-save"
          >
            {mut.isPending ? "Saving…" : "Save approval rule"}
          </Button>
          {mut.isSuccess && !dirty ? (
            <span
              className="text-xs text-muted-foreground"
              data-testid="settings-tenant-self-approval-saved"
            >
              Self-approval is {setting.stored ? "on" : "off"}.
            </span>
          ) : null}
        </div>
      )}
      {setting.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-self-approval-error">
            {setting.error.message}
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}
