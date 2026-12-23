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
  DEFAULT_GATE_MODE,
  GATE_MODE_OPTIONS,
  GateMode,
  describeGateMode,
  parseGateMode,
} from "../gate-mode";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import { invalidateApprovals } from "@/lib/api/approvals";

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

// Slice 613: PATCH the per-tenant control-bundle gate policy via the same
// slice-144 BFF route `patchTenantName` uses. No backend change — slice 608
// taught `PATCH /v1/tenants/{id}` to accept `bundle_gate_mode`. The response
// carries the persisted tenant row including the authoritative
// `bundle_gate_mode`; we parse it fail-safe-toward-strict.
async function patchTenantGateMode(
  id: string,
  bundle_gate_mode: GateMode,
): Promise<{ tenant: { bundle_gate_mode: GateMode } }> {
  const res = await fetch(`/api/tenants/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ bundle_gate_mode }),
  });
  if (!res.ok) {
    const err = new Error(
      await upstreamErrorMessage(res, `set gate policy: ${res.status}`),
    ) as Error & { status?: number };
    err.status = res.status;
    throw err;
  }
  const json = (await res.json()) as {
    tenant?: { bundle_gate_mode?: unknown };
  };
  return {
    tenant: { bundle_gate_mode: parseGateMode(json.tenant?.bundle_gate_mode) },
  };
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

// Slice 613: per-tenant control-bundle gate-policy control. Lives inside the
// admin-gated TenantSection (the same admin/super_admin authority that gates
// the upstream PATCH). Drives the existing `PATCH /v1/tenants/{id}` surface
// (slice 608) — no new backend.
//
// READ-PATH NOTE (JUDGMENT — slice 613 decisions D1): this control does not
// read the stored `bundle_gate_mode`. It predates `GET /v1/tenants/{id}`
// (#3210), which now returns it. So the control pre-selects the
// documented default (`strict` — slice 608 D2, which is exactly what the gate
// enforces for an unchanged tenant) and, after a successful PATCH, reflects
// the authoritative value the PATCH response returns. The pending-vs-persisted
// distinction is surfaced honestly to the operator.
function GatePolicyControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  // The committed value is what the server last confirmed (PATCH response) or
  // the documented default before any change this session. `selected` is the
  // operator's in-flight choice; it can diverge from `committed` until Save.
  const [committed, setCommitted] = useState<GateMode>(DEFAULT_GATE_MODE);
  const [selected, setSelected] = useState<GateMode>(DEFAULT_GATE_MODE);
  const [saved, setSaved] = useState(false);

  const mut = useMutation({
    mutationFn: (next: GateMode) => patchTenantGateMode(tenantId, next),
    onSuccess: (resp) => {
      const mode = resp.tenant.bundle_gate_mode;
      setCommitted(mode);
      setSelected(mode);
      setSaved(true);
    },
  });

  const dirty = selected !== committed;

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
          {noun}. Until you change it, this {noun} uses the default (
          <code>strict</code>).
        </p>
      </div>
      <select
        className="rounded-md border border-border bg-background px-2 py-1 text-sm focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-50"
        value={selected}
        disabled={mut.isPending}
        onChange={(e) => {
          setSelected(parseGateMode(e.target.value));
          setSaved(false);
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
        {describeGateMode(selected)}
      </p>
      <div className="flex items-center gap-3">
        <Button
          type="button"
          size="sm"
          onClick={() => {
            setSaved(false);
            mut.mutate(selected);
          }}
          disabled={!dirty || mut.isPending}
          data-testid="settings-tenant-gate-policy-save"
        >
          {mut.isPending ? "Saving…" : "Save gate policy"}
        </Button>
        {saved && !dirty ? (
          <span
            className="text-xs text-muted-foreground"
            data-testid="settings-tenant-gate-policy-saved"
          >
            Gate policy set to <code>{committed}</code>.
          </span>
        ) : null}
      </div>
      {mut.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-gate-policy-error">
            {(mut.error as Error).message}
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

// #3210: Allow self-approval (ADR 0024). The value shown is always the
// server's: an unread value is shown as unknown, never as "off".
async function allowSelfApprovalRequest(
  id: string,
  init?: RequestInit,
): Promise<boolean> {
  const res = await fetch(`/api/tenants/${encodeURIComponent(id)}`, {
    cache: "no-store",
    ...init,
  });
  if (!res.ok) {
    throw new Error(
      await upstreamErrorMessage(res, `self-approval setting: ${res.status}`),
    );
  }
  const json = (await res.json()) as {
    tenant?: { allow_self_approval?: unknown };
  };
  const allow = json.tenant?.allow_self_approval;
  if (typeof allow !== "boolean") {
    throw new Error("self-approval setting: malformed response");
  }
  return allow;
}

function SelfApprovalControl({
  tenantId,
  noun,
}: {
  tenantId: string;
  noun: string;
}) {
  const qc = useQueryClient();
  const queryKey = ["tenant", tenantId, "allow-self-approval"];
  const current = useQuery({
    queryKey,
    queryFn: () => allowSelfApprovalRequest(tenantId),
    staleTime: 0,
  });
  // null: the operator has not touched the box, so it shows the stored value.
  const [edited, setEdited] = useState<boolean | null>(null);
  const checked = edited ?? current.data ?? false;

  const mut = useMutation({
    mutationFn: (allow: boolean) =>
      allowSelfApprovalRequest(tenantId, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ allow_self_approval: allow }),
      }),
    onSuccess: (allow) => {
      qc.setQueryData(queryKey, allow);
      setEdited(null);
      // The approvals inbox lists own requests only while this is on.
      void invalidateApprovals(qc);
    },
    // A failed save may still have been stored (a lost response), so drop
    // the cached value and read it again.
    onError: () => {
      setEdited(null);
      void invalidateApprovals(qc);
      return qc.resetQueries({ queryKey });
    },
  });

  // A failed refetch leaves the old value in the cache: that is not known.
  const known = current.data !== undefined && !current.isError;
  const dirty = known && checked !== current.data;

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
      {current.isLoading ? (
        <Skeleton className="h-8 w-48" />
      ) : !known ? (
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
              checked={checked}
              disabled={mut.isPending}
              onCheckedChange={(v) => {
                mut.reset();
                setEdited(v === true);
              }}
              data-testid="settings-tenant-self-approval-checkbox"
            />
            Allow self-approval
          </label>
          <Button
            type="button"
            size="sm"
            onClick={() => mut.mutate(checked)}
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
              Self-approval is {current.data ? "on" : "off"}.
            </span>
          ) : null}
        </div>
      )}
      {current.error || mut.error ? (
        <Alert variant="destructive">
          <AlertDescription data-testid="settings-tenant-self-approval-error">
            {((mut.error ?? current.error) as Error).message}
          </AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}
