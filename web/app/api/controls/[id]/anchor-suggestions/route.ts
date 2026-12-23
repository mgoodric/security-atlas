// #3215 — BFF for GET /v1/controls/{id}/anchor-suggestions. The platform is the gate on
// who may read; its status passes through.

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function GET(
  _req: Request,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return forwardJSON(`/v1/controls/${id}/anchor-suggestions`, {
    method: "GET",
  });
}
