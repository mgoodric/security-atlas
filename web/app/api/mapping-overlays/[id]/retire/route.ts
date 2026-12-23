// #3220 — BFF for POST /v1/mapping-overlays/{id}/retire.

import type { NextRequest } from "next/server";

import { forwardJSON, noStore, rejectNonUUID } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(
  req: NextRequest,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return noStore(
    await forwardJSON(`/v1/mapping-overlays/${id}/retire`, {
      method: "POST",
      jsonBody: pickBody(body, ["reason"]),
    }),
  );
}
