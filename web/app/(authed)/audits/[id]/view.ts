// #2117 — pure helpers for the /audits/[id] detail page, kept out of the
// component so vitest covers them without a DOM.

import type { AuditPeriod as WorkspacePeriod } from "@/lib/api/audit";
import type {
  AuditPeriod,
  ControlStateResponse,
} from "@/lib/api/audit-periods";
import { APIError } from "@/lib/api/base";

/** #2118: the name an admin sees for an assigned auditor or a candidate:
 *  the display name, else the email, else the bare id (a grant whose user
 *  has since been deleted still lists, so it can be removed). */
export function auditorLabel(a: {
  user_id: string;
  display_name: string;
  email: string;
}): string {
  if (a.display_name && a.email) return `${a.display_name} (${a.email})`;
  return a.display_name || a.email || a.user_id;
}

/** #2118: the toast for a failed assign or remove. A 404 on remove means
 *  the grant is already gone; on assign it means the period is. */
export function auditorChangeErrorMessage(
  err: unknown,
  change: "assign" | "remove",
): string {
  if (err instanceof APIError) {
    if (err.status === 403) {
      return "Only an admin can change this period's auditors.";
    }
    if (err.status === 404) {
      return change === "remove"
        ? "That auditor is no longer assigned to this period."
        : "This audit period no longer exists.";
    }
    return `Could not change the auditors: ${err.message}`;
  }
  return "Could not change the auditors.";
}

/** The freeze confirm's prompt. Freezing is irreversible, and the text
 *  says so before the operator commits. */
export const FREEZE_CONFIRM_PROMPT =
  "Freeze this audit period? This can't be undone.";

export const FREEZE_CONFIRM_DETAIL =
  "The period's evidence becomes immutable: samples draw only from evidence observed up to this moment, and the period can't be unfrozen or edited. A hash of the frozen state is recorded. Live work outside the audit carries on as normal.";

export type ControlStateSummary = {
  count: number;
  latestResult: string | null;
  latestObservedAt: string | null;
};

/** Rolls the horizon read for one control into what its row shows: how
 *  many observations fall inside the period, and the latest one. */
export function summarizeControlState(
  resp: ControlStateResponse,
): ControlStateSummary {
  const obs = resp.observations ?? [];
  let latest: (typeof obs)[number] | null = null;
  for (const o of obs) {
    if (!latest || o.observed_at > latest.observed_at) latest = o;
  }
  return {
    count: obs.length,
    latestResult: latest?.result ?? null,
    latestObservedAt: latest?.observed_at ?? null,
  };
}

/** The toast for a failed freeze. The platform owns the role decision;
 *  the page only says what it answered. */
export function freezeErrorMessage(err: unknown): string {
  if (err instanceof APIError) {
    if (err.status === 403) {
      return "You don't have permission to freeze this audit period.";
    }
    if (err.status === 409) {
      return "This audit period is already frozen.";
    }
    return `Could not freeze the audit period: ${err.message}`;
  }
  return "Could not freeze the audit period.";
}

/** The period in the shape the audit workspace's ControlWorkspace takes,
 *  so populations, samples and notes reuse that component. The grant
 *  fields describe an auditor assignment, which a GRC engineer viewing
 *  the period does not have; they are left empty. */
export function toWorkspacePeriod(p: AuditPeriod): WorkspacePeriod {
  return {
    audit_period_id: p.id,
    name: p.name,
    framework_version_id: p.framework_version_id,
    period_start: p.period_start,
    period_end: p.period_end,
    status: p.status,
    frozen_at: p.frozen_at ?? null,
    granted_at: "",
    granted_by: "",
  };
}
