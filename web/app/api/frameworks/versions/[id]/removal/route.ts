// #3327 — BFF for POST /v1/frameworks/versions/{id}/removal.

import type { NextRequest } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

export async function POST(
  _req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  return forwardJSON(`/v1/frameworks/versions/${id}/removal`, {
    method: "POST",
  });
}
