// #3225 — BFF proxy for local invites.
//
// GET  /api/admin/users/invites -> upstream GET  /v1/admin/users/invites
// POST /api/admin/users/invites -> upstream POST /v1/admin/users/invites
//
// Authority is enforced upstream (tenant admin, own tenant). The create
// response carries the one-time link token, so it is never cached.

import { forwardJSON, noStore } from "@/lib/api/bff";

export async function GET(): Promise<Response> {
  return noStore(await forwardJSON("/v1/admin/users/invites"));
}

export async function POST(req: Request): Promise<Response> {
  const jsonBody = await req.json().catch(() => ({}));
  return noStore(
    await forwardJSON("/v1/admin/users/invites", { method: "POST", jsonBody }),
  );
}
