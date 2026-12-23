// #3327 — BFF for DELETE /v1/frameworks/versions/{id}.

import type { NextRequest } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function DELETE(
  req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const confirm = req.nextUrl.searchParams.get("confirm") ?? "";
  return forwardJSON(
    `/v1/frameworks/versions/${id}?confirm=${encodeURIComponent(confirm)}`,
    { method: "DELETE" },
  );
}
