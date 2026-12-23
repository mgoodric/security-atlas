// #3226 — BFF proxy for POST /v1/admin/users/{id}/password-reset. Authority
// is enforced upstream. The response carries the link's token once, so it is
// never cached.

import { forwardJSON, noStore, rejectNonUUID } from "@/lib/api/bff";

export async function POST(
  _req: Request,
  ctx: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return noStore(
    await forwardJSON(
      `/v1/admin/users/${encodeURIComponent(id)}/password-reset`,
      { method: "POST" },
    ),
  );
}
