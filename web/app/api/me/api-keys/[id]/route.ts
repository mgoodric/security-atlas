// #3224 — BFF proxy for DELETE /v1/me/api-keys/{id}.

import { forwardJSON, rejectUnsafeSegment, SEGMENT } from "@/lib/api/bff";

export async function DELETE(
  _req: Request,
  ctx: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await ctx.params;
  const bad = rejectUnsafeSegment({ id }, SEGMENT.credentialID);
  if (bad) return bad;
  return forwardJSON(`/v1/me/api-keys/${encodeURIComponent(id)}`, {
    method: "DELETE",
  });
}
