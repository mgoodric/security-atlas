// #3225 — cancel an open invite.

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function POST(
  _req: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return forwardJSON(
    `/v1/admin/users/invites/${encodeURIComponent(id)}/cancel`,
    { method: "POST" },
  );
}
