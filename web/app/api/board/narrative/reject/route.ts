// #3440 — BFF proxy for `POST /v1/board/narrative/reject`: delete an
// unapproved section draft. Body forwarded verbatim:
// { record_id, content_hash }.

import { type NextRequest, NextResponse } from "next/server";

import { forwardJSON } from "@/lib/api/bff";

export async function POST(req: NextRequest): Promise<Response> {
  let body: unknown;
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "invalid JSON body" }, { status: 400 });
  }
  return forwardJSON("/v1/board/narrative/reject", {
    method: "POST",
    jsonBody: body,
  });
}
