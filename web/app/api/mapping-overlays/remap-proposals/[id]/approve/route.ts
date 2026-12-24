// #3329 — BFF for POST /v1/mapping-overlays/remap-proposals/{id}/approve.
// The platform keeps its role and people-only checks. Only scf_id is
// forwarded.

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
      `/v1/mapping-overlays/remap-proposals/${encodeURIComponent(id)}/approve`,
      { method: "POST", jsonBody: pickBody(body, ["scf_id"]) },
    ),
  );
}
