// #3385 — audit workspace BFF: rate or close a finding.
//
//   POST /v1/audit-notes/{id}/finding-events
//
// The platform decides who may and validates the body; this BFF forwards it.

import { NextRequest } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function POST(
  req: NextRequest,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  let body: unknown;
  try {
    body = await req.json();
  } catch {
    body = {};
  }
  return forwardJSON(
    `/v1/audit-notes/${encodeURIComponent(id)}/finding-events`,
    { method: "POST", jsonBody: body },
  );
}
