// #3349 — BFF for /v1/mapping-overlays/carry-over: what carrying mappings to
// a corrected version of your own framework would add (GET), and adding the
// chosen ones (POST). The platform keeps its role guard and every rule; its
// refusals pass through for the page to show.

import { NextResponse } from "next/server";

import { forwardJSON, noStore } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

const FIELDS = ["from", "to", "digest", "mapping_ids"] as const;

export async function GET(req: Request) {
  const params = new URL(req.url).searchParams;
  const to = params.get("to") ?? "";
  if (!to) {
    return NextResponse.json({ error: "to is required" }, { status: 400 });
  }
  const qs = new URLSearchParams({ to });
  const from = params.get("from");
  if (from) qs.set("from", from);
  return noStore(
    await forwardJSON(`/v1/mapping-overlays/carry-over?${qs.toString()}`),
  );
}

export async function POST(req: Request) {
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return noStore(
    await forwardJSON("/v1/mapping-overlays/carry-over", {
      method: "POST",
      jsonBody: pickBody(body, FIELDS),
    }),
  );
}
