// #3229 — one decision on an AI proposal:
// POST /v1/mcp/write-proposals/{id}/{confirm|reject}.
//
// The id must be a UUID and the action one of the two verbs, so nothing
// else reaches the upstream path. Only a rejection's reason and the version
// of the review an approval was shown are forwarded.
// The platform decides who may do either.

import { NextResponse } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

const ACTIONS = new Set(["confirm", "reject"]);

export async function POST(
  req: Request,
  ctx: { params: Promise<{ id: string; action: string }> },
) {
  const { id, action } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  if (!ACTIONS.has(action)) {
    return NextResponse.json({ error: "unknown action" }, { status: 404 });
  }
  const raw = (await req.json().catch(() => null)) as {
    reason?: unknown;
    review_version?: unknown;
  } | null;
  let body: { reason: string } | { review_version: string };
  if (action === "confirm") {
    const version = raw?.review_version;
    if (typeof version !== "string" || !version) {
      return NextResponse.json(
        { error: "review_version is required" },
        { status: 400 },
      );
    }
    body = { review_version: version };
  } else {
    const reason = raw?.reason;
    if (typeof reason !== "string" || !reason.trim()) {
      return NextResponse.json(
        { error: "a reason is required" },
        { status: 400 },
      );
    }
    body = { reason: reason.trim() };
  }
  return forwardJSON(
    `/v1/mcp/write-proposals/${encodeURIComponent(id)}/${action}`,
    { method: "POST", jsonBody: body },
  );
}
