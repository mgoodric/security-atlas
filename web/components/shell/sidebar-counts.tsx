// Slice 214 — sidebar item count badges (Controls + Risks).
//
// Closes the parity gap surfaced by slice 204's audit fleet: the
// mockup at `Plans/_archive/mockups/audits.html` (lines 63-76) shows two
// sidebar rows carrying right-aligned count badges:
//
//   - Controls   |  mono "82"  (muted)
//   - Risks      |  mono "3"   (rose — high-severity tier)
//
// The live sidebar (`web/components/shell/sidebar.tsx`) rendered
// bare text labels. This module supplies the two badges, mounted in
// the sidebar's NAV map for the Controls + Risks rows only.
//
// Behavior (parallels slice 213's `in-progress-audit-pill.tsx`):
//
//   - Reads the existing per-page BFF routes — `/api/controls-list`
//     (tenant controls, issue #1741) for the controls count, `/api/risks` (slice 100)
//     for the risks count. No new platform endpoint (P0-214-1).
//   - TanStack Query handles the request lifecycle. `staleTime: 60_000`
//     + `refetchInterval: 60_000` per AC-3 — a 60s low-priority
//     refresh that surfaces operator-attention spikes (new risk,
//     deleted controls) without hammering the BFF (P0-214-3).
//   - Renders NOTHING (null) on loading / error / zero (P0-214-2:
//     silent absence > a `0` badge). Sidebar render is not blocked on
//     the count fetch (P0-214-4); the badges fade in on resolve.
//   - Subtle `animate-pulse` is bound to `isFetching` so the pulse
//     marks the active refresh tick, not a permanent decoration.
//
// Query key choice (distinct from the parent pages' keys): the
// `/controls` page uses `["controls","list",scopeArg ?? "all"]` —
// these badges use `["sidebar","controls-count"]`. This split costs
// one extra fetch when on `/controls`, but the alternative
// (subscribing to the page's parameterized key) would couple the
// badge to the page's filter state and refetch on every filter
// toggle. With a 60s stale window the cost is negligible.
//
// Constitutional invariants:
//   - Invariant 6 (tenant isolation): the BFFs forward the bearer
//     cookie; the platform enforces RLS. The badges never read or
//     forward a tenant_id.
//   - Invariant 9 (manual evidence is first-class): the controls
//     count includes manual controls; the count is "anchors with
//     state for this tenant" — manual or automated, same lifecycle.

"use client";

import { useQuery } from "@tanstack/react-query";

import {
  approvalCountsQuery,
  fetchApprovalCounts,
  type ApprovalsResponse,
} from "@/lib/api/approvals";
import { useSessionTenant } from "@/components/session-tenant-context";
import { fetchMyControlsTotal } from "@/lib/api/controls-list";
// The Risks badge counts the open, non-roll-up risks in the High severity
// band (slice 214 D1: the mockup's rose count is the high tier). Since
// #2490 the platform counts them (`?severity_band=high`, the bands of
// risk.SeverityBand, FAIR left out) and the badge reads `total` off a
// one-row page, instead of downloading the register every 60s.
import { fetchHighSeverityRiskTotal } from "@/lib/api/risks";

/**
 * Slice 681 / ATLAS-036 — the badge's accessible + visible label text.
 *
 * The audit found the rose "10" reads as a TOTAL risk count (the
 * register had 20+ rows). It is actually the count of HIGH-SEVERITY
 * risks — the `aria-label` already said so, but nothing visual or
 * on-hover conveyed it, so a sighted operator misread it.
 *
 * The fix (presentation only — the threshold is unchanged, slice 681
 * anti-criterion):
 *   - `marker`: a small "▲" glyph rendered BEFORE the count. A triangle
 *     reads as "elevated / attention" rather than "total", so the badge
 *     no longer looks like a neutral tally. It is `aria-hidden` in the
 *     component (the label already carries the meaning).
 *   - `ariaLabel` / `title`: "N high-severity risks" — the same string
 *     for screen-reader (`aria-label`) and sighted-hover (`title`), so
 *     the disambiguation is reachable by both. Singular/plural correct.
 *
 * Pure + unit-tested here so the wording is pinned without a React tree.
 */
export const HIGH_SEVERITY_BADGE_MARKER = "▲";

export function highSeverityBadgeLabel(count: number): string {
  const noun = count === 1 ? "high-severity risk" : "high-severity risks";
  return `${count} ${noun}`;
}

/**
 * Common Tailwind class set for the count badge. Right-aligned via
 * `ml-auto` (sits inside the sidebar Link, which is a flex row).
 * Mono + tight tracking matches the mockup's `mono text-[10px]`.
 */
const BADGE_BASE =
  "ml-auto inline-flex items-center text-[10px] font-mono tabular-nums leading-none";

/**
 * Subtle pulse during refetch only — not a permanent decoration.
 * Refresh tick at 60s; this gives the operator a visible "the
 * sidebar is alive" cue without being noisy at steady state.
 */
function pulseClass(isFetching: boolean): string {
  return isFetching ? "animate-pulse" : "";
}

// Issue #1741 — the badge counts the tenant's own active controls, the
// same set the /controls page lists by default. It used to count the
// first page of SCF catalog anchors, which read "100" on a tenant with
// 39 controls.
//
// Issue #1832 — the badge reads the same `total` as the page
// (`/api/controls-list?include=state` → CountActiveControls) off a
// one-row page, through the shared `activeControlsTotal`, so the two
// numbers come from one query and cannot drift.
export function ControlsCountBadge() {
  const q = useQuery<number>({
    queryKey: ["sidebar", "controls-count"],
    queryFn: fetchMyControlsTotal,
    staleTime: 60_000,
    refetchInterval: 60_000,
    // Fail closed: any error => render nothing.
    retry: false,
  });

  if (q.isLoading || q.isError || !q.data) return null;

  const count = q.data;

  return (
    <span
      data-testid="sidebar-controls-count"
      className={`${BADGE_BASE} text-muted-foreground ${pulseClass(
        q.isFetching,
      )}`}
      aria-label={`${count} controls`}
    >
      {count}
    </span>
  );
}

export function RisksCountBadge() {
  const q = useQuery<number>({
    queryKey: ["sidebar", "risks-count"],
    queryFn: fetchHighSeverityRiskTotal,
    staleTime: 60_000,
    refetchInterval: 60_000,
    retry: false,
  });

  if (q.isLoading || q.isError || !q.data) return null;

  const count = q.data;

  // Slice 681 / ATLAS-036 — the rose count is disambiguated as
  // high-severity (not a total) by a leading "▲" marker glyph + an
  // accessible/hover label. The count is LIVE: TanStack Query refetches
  // every 60s (refetchInterval above), so adding a high-severity risk
  // surfaces in the badge within one refresh tick (documented cadence,
  // decisions log D3).
  const label = highSeverityBadgeLabel(count);
  return (
    <span
      data-testid="sidebar-risks-count"
      className={`${BADGE_BASE} gap-0.5 text-rose-600 dark:text-rose-400 ${pulseClass(
        q.isFetching,
      )}`}
      aria-label={label}
      title={label}
    >
      <span aria-hidden className="text-[8px] leading-none">
        {HIGH_SEVERITY_BADGE_MARKER}
      </span>
      {count}
    </span>
  );
}

/** #2119 — "N waiting for your approval", for aria-label and title. */
export function approvalsBadgeLabel(count: number): string {
  return `${count} waiting for your approval`;
}

// #2119 — the Approvals row's badge: how many records the caller can
// approve now. It reads the platform's server-side `total`, the number the
// /approvals page lists, in a counts-only read (approvalCountsQuery, keyed
// by tenant) that every approval flow invalidates with the page's (#3229).
// Renders nothing on loading, error or zero, like the other badges.
export function ApprovalsCountBadge() {
  const tenantId = useSessionTenant();
  const q = useQuery<ApprovalsResponse>({
    ...approvalCountsQuery(tenantId),
    queryFn: fetchApprovalCounts,
    staleTime: 60_000,
    refetchInterval: 60_000,
    retry: false,
  });

  if (q.isLoading || q.isError || !q.data || q.data.total === 0) return null;

  const label = approvalsBadgeLabel(q.data.total);
  return (
    <span
      data-testid="sidebar-approvals-count"
      className={`${BADGE_BASE} font-semibold text-foreground ${pulseClass(
        q.isFetching,
      )}`}
      aria-label={label}
      title={label}
    >
      {q.data.total}
    </span>
  );
}
