// #3215 — BFF for GET /v1/controls/{id}/versions. The platform is the gate on
// who may read; its status passes through.

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function GET(
  req: Request,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  // Only the one parameter the platform reads is forwarded.
  const bare = new URL(req.url).searchParams.get("note_authors") === "false";
  const query = bare ? "?note_authors=false" : "";
  return forwardJSON(`/v1/controls/${id}/versions${query}`, { method: "GET" });
}
