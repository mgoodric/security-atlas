// Slice 042 — audit workspace BFF: GET /v1/me/notifications proxy (slice 029).
//
// Returns the caller's notifications + unread_count. The platform scopes
// to caller.UserID — the auditor only ever sees their own notifications.

import { forwardJSON } from "@/lib/api/bff";

// #3256, #3284: the page asks for further pages with limit and cursor; only
// those two are forwarded.
export async function GET(req: Request) {
  const asked = new URL(req.url).searchParams;
  const q = new URLSearchParams();
  for (const key of ["limit", "cursor"]) {
    const v = asked.get(key);
    if (v !== null) q.set(key, v);
  }
  const query = q.toString();
  return forwardJSON(`/v1/me/notifications${query ? `?${query}` : ""}`);
}
