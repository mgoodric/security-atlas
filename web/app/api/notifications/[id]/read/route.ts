// #3231 — BFF proxy for PATCH /v1/me/notifications/{id}/read. The platform
// marks only the caller's own notification.

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function PATCH(
  _request: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return forwardJSON(`/v1/me/notifications/${encodeURIComponent(id)}/read`, {
    method: "PATCH",
  });
}
