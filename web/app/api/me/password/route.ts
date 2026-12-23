// #3226 — BFF proxy for POST /v1/me/password (change your own local
// password). The platform checks the current password, rate-limits wrong
// guesses and ends every other session; this one keeps its cookie.

import { NextResponse } from "next/server";

import { forwardJSON, noStore } from "@/lib/api/bff";

export async function POST(req: Request): Promise<Response> {
  let body: { current_password?: unknown; new_password?: unknown };
  try {
    body = (await req.json()) as typeof body;
  } catch {
    return NextResponse.json({ error: "invalid JSON body" }, { status: 400 });
  }
  return noStore(
    await forwardJSON("/v1/me/password", {
      method: "POST",
      jsonBody: {
        current_password: body.current_password,
        new_password: body.new_password,
      },
    }),
  );
}
