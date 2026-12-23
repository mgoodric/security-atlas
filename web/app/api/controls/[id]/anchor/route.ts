// #3215 — BFF for POST /v1/controls/{id}/anchor. Only the listed fields are
// forwarded. The platform refuses a caller who may not change controls.

import type { NextRequest } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(
  req: NextRequest,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return forwardJSON(`/v1/controls/${id}/anchor`, {
    method: "POST",
    jsonBody: pickBody(body, [
      "scf_id",
      "scf_release",
      "anchor_fit",
      "anchor_fit_note",
    ]),
  });
}
