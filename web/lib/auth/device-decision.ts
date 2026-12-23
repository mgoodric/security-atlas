// #3232 — the device page's reading of an approval answer. Client-safe.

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
