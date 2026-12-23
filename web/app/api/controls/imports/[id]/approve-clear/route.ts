// #1785 — BFF for POST /v1/controls/imports/{id}/approve-clear. Body:
// {"answers": [...]}, one per row to approve (#3319). Only that field is
// forwarded. A 409 while another approve-clear of the batch runs passes
// through.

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
  return forwardJSON(`/v1/controls/imports/${id}/approve-clear`, {
    method: "POST",
    jsonBody: pickBody(body, ["answers"]),
  });
}
