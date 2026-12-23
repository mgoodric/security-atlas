// #3229 — BFF proxy for GET /v1/mcp/write-proposals/{id}: one AI proposal,
// whether the caller may decide it, and what it would change.

import { forwardJSON, noStore, rejectNonUUID } from "@/lib/api/bff";

export async function GET(
  _req: Request,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return noStore(
    await forwardJSON(`/v1/mcp/write-proposals/${encodeURIComponent(id)}`),
  );
}
