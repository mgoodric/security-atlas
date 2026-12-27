// #3530 — how /admin/super-admins words why a grant ended. A record with no
// cause says so: the page does not guess one.

import type { EndedSuperAdminGrant } from "@/lib/api/admin";

const LABELS: Record<NonNullable<EndedSuperAdminGrant["cause"]>, string> = {
  demoted: "Removed by a super admin",
  membership_removed: "Ended with a membership",
  account_reactivated: "Ended when the account was reactivated",
};

export function endedGrantCause(cause: EndedSuperAdminGrant["cause"]): string {
  return (cause && LABELS[cause]) || "Not recorded";
}
