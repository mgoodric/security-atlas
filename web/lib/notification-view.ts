// #3231 — how /notifications renders one in-app notification: a heading and
// the lines under it, each with a link when the payload carries an in-app
// path. Pure, so vitest covers it.

import type { Notification } from "@/lib/api/audit";
import {
  EVIDENCE_STALENESS_TYPE,
  toStalenessView,
} from "@/lib/api/staleness-notification";

export const CONTROL_OWNER_ASSIGNED_TYPE = "control.owner_assigned";

// SCIM refused to deactivate the last super admin who can sign in.
const SUPER_ADMIN_REFUSED_TYPE = "super_admin.deprovision_refused";

const TYPE_LABELS: Record<string, string> = {
  "audit_note.reply": "Reply on an audit note",
  "control.drift": "Control drift",
  policy_ack_due: "Policy acknowledgement due",
  risk_review_overdue: "Risk review overdue",
  audit_period_assignment: "Audit-period assignment",
  "decision.overdue": "Decision overdue",
  access_review_due: "Access review due",
  "security_training.overdue": "Security training overdue",
  "personnel_security.offboarding_overdue": "Offboarding overdue",
  "backup.failure": "Backup failed",
};

export type NotificationLine = {
  text: string;
  // The action to take, when the notification names one.
  action?: string;
  href?: string;
};

export type NotificationView = {
  heading: string;
  lines: NotificationLine[];
};

// inAppPath admits a same-origin path only: a payload never sends the
// reader to another site.
export function inAppPath(v: unknown): string | undefined {
  if (typeof v !== "string") return undefined;
  if (!v.startsWith("/") || v.startsWith("//") || v.includes("\\")) {
    return undefined;
  }
  return v;
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

// mergeNotificationPages flattens the pages. A row marked read between two
// fetches moves down the list and can repeat: keep its first copy.
export function mergeNotificationPages(
  pages: { notifications: Notification[] }[],
): Notification[] {
  const byID = new Map<string, Notification>();
  for (const page of pages) {
    for (const n of page.notifications) {
      if (!byID.has(n.id)) byID.set(n.id, n);
    }
  }
  return [...byID.values()];
}

export function notificationView(n: Notification): NotificationView {
  const p = n.payload ?? {};
  if (n.type === CONTROL_OWNER_ASSIGNED_TYPE) {
    const controls = Array.isArray(p.controls)
      ? (p.controls as Record<string, unknown>[])
      : [];
    return {
      heading:
        controls.length === 1
          ? "You were made the owner of a control"
          : `You were made the owner of ${controls.length} controls`,
      lines: controls.map((c) => ({
        text: str(c.title) || str(c.control_id),
        action: str(c.action) || undefined,
        href: inAppPath(c.link),
      })),
    };
  }
  if (n.type === EVIDENCE_STALENESS_TYPE) {
    const v = toStalenessView(n)!;
    return {
      heading: v.label,
      lines: [{ text: v.message, href: inAppPath(v.freshnessViewUrl) }],
    };
  }
  if (n.type === SUPER_ADMIN_REFUSED_TYPE) {
    return {
      heading: "Deactivation of the last super admin was refused",
      lines: [
        {
          text: "The account stays active. Grant super admin to someone else, then deactivate it again.",
          href: "/admin/super-admins",
        },
      ],
    };
  }
  return { heading: TYPE_LABELS[n.type] ?? "Notification", lines: [] };
}
