// #3327 — BFF for PATCH and DELETE /v1/frameworks/{id}: rename or remove
// your organisation's own framework.

import { type NextRequest, NextResponse } from "next/server";

import { forwardJSON, rejectNonUUID } from "@/lib/api/bff";

type Params = { params: Promise<{ id: string }> };

export async function PATCH(req: NextRequest, { params }: Params) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const body = await req.json().catch(() => null);
  if (typeof body?.name !== "string") {
    return NextResponse.json(
      { error: "body must be JSON with a name" },
      { status: 400 },
    );
  }
  return forwardJSON(`/v1/frameworks/${id}`, {
    method: "PATCH",
    jsonBody: { name: body.name },
  });
}

export async function DELETE(req: NextRequest, { params }: Params) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const query = new URLSearchParams({
    confirm: req.nextUrl.searchParams.get("confirm") ?? "",
    digest: req.nextUrl.searchParams.get("digest") ?? "",
  });
  return forwardJSON(`/v1/frameworks/${id}?${query}`, { method: "DELETE" });
}
