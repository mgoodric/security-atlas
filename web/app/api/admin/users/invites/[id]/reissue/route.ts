// #3225 — new link for an open invite; the old one stops working. The
// response carries the one-time token, so it is never cached.

import { forwardJSON, noStore, rejectNonUUID } from "@/lib/api/bff";

export async function POST(
  req: Request,
  { params }: { params: Promise<{ id: string }> },
): Promise<Response> {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const jsonBody = await req.json().catch(() => ({}));
  return noStore(
    await forwardJSON(
      `/v1/admin/users/invites/${encodeURIComponent(id)}/reissue`,
      { method: "POST", jsonBody },
    ),
  );
}
