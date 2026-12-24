// What the Users page says about a super admin grant after removing a
// membership. Pure, so the node vitest tier covers it.

import type { RevokeUserResult } from "@/lib/api/admin";

export function removalGrantNotice(
  outcome: RevokeUserResult["super_admin_grant"],
): string | null {
  switch (outcome) {
    case "ended":
      return "This account held a super admin grant. Removing the membership ended it; re-adding the account does not bring it back.";
    case "held_no_sign_in":
      return "This account holds the only super admin grant and could not sign in. The membership was removed and the grant kept, so an operator can restore it.";
    default:
      return null;
  }
}
