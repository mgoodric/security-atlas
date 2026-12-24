// #3232 — the device page's reading of an approval answer. Client-safe.

import { upstreamErrorText } from "@/lib/api/_shared";

export type DeviceAction = "approve" | "deny";

// deviceSignInURL sends the user to sign in and back with the code kept.
export function deviceSignInURL(userCode: string): string {
  const target = userCode
    ? `/oauth/device?user_code=${encodeURIComponent(userCode)}`
    : "/oauth/device";
  return `/login?from=${encodeURIComponent(target)}`;
}

// isDecisionRecorded is true only for the platform's own acknowledgement:
// a 200 alone can be a followed redirect to an HTML page.
export function isDecisionRecorded(
  action: DeviceAction,
  body: unknown,
): boolean {
  const want = action === "approve" ? "approved" : "denied";
  return (body as { status?: unknown } | null)?.status === want;
}

// decisionErrorMessage turns a refused decision into words for the person at
// the page. It never shows the response body (#3247). Approve answers
// expired_token or invalid_grant; Deny answers expired_token, or 404 for a
// used code.
export function decisionErrorMessage(status: number, body: unknown): string {
  // RFC 8628 puts its code in `error`; a 5xx reads as none (#2433).
  const code = upstreamErrorText(status, body, "");
  const restart = "Run the sign-in command again to get a new code.";
  if (code === "access_denied") {
    return "Sign out, sign in again, then approve this device.";
  }
  if (code === "expired_token") return `This code has expired. ${restart}`;
  if (code === "invalid_grant") {
    return `This code has already been used or denied. ${restart}`;
  }
  if (status === 404) {
    return "This code was not found or has already been used. Check that it matches your terminal.";
  }
  return `The request failed (HTTP ${status}). Try again.`;
}
