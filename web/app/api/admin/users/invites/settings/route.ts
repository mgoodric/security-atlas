// #3225 — PUT /api/admin/users/invites/settings turns local invites on or
// off for the caller's tenant.

import { forwardJSON } from "@/lib/api/bff";

export async function PUT(req: Request): Promise<Response> {
  const jsonBody = await req.json().catch(() => ({}));
  return forwardJSON("/v1/admin/users/invites/settings", {
    method: "PUT",
    jsonBody,
  });
}
