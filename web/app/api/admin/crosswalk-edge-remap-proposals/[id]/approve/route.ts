// #3329 — BFF for POST /v1/admin/crosswalk-edge-remap-proposals/{id}/approve.
// The platform admits super-admins only. Only scf_id and content_digest
// are forwarded, with the caller's own bearer.

import { forwardJSON, noStore, rejectNonUUID } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(
  req: Request,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return noStore(
    await forwardJSON(
      `/v1/admin/crosswalk-edge-remap-proposals/${encodeURIComponent(
        id,
      )}/approve`,
      {
        method: "POST",
        jsonBody: pickBody(body, ["scf_id", "content_digest"]),
      },
    ),
  );
}
