// #3224 — BFF proxy for /v1/me/api-keys (the caller's own assistant keys).
//
// The POST answer carries the key once. It is passed through, never cached
// and never logged.

import { NextResponse } from "next/server";

import { forwardJSON, noStore } from "@/lib/api/bff";

export async function GET(): Promise<Response> {
  return noStore(await forwardJSON("/v1/me/api-keys"));
}

export async function POST(request: Request): Promise<Response> {
  let jsonBody: unknown;
  try {
    jsonBody = await request.json();
  } catch {
    return NextResponse.json({ error: "invalid JSON body" }, { status: 400 });
  }
  return noStore(
    await forwardJSON("/v1/me/api-keys", { method: "POST", jsonBody }),
  );
}
