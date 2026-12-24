// #3440 — BFF proxy for `GET /v1/board/narrative`, the stored narrative
// sections of a period. Read only; nothing is generated. The platform decides
// which sections the caller sees.

import { type NextRequest } from "next/server";

import { forwardJSON } from "@/lib/api/bff";

export async function GET(req: NextRequest): Promise<Response> {
  const periodEnd = new URL(req.url).searchParams.get("period_end") ?? "";
  return forwardJSON(
    `/v1/board/narrative?period_end=${encodeURIComponent(periodEnd)}`,
  );
}
