// #1802 — BFF for POST /v1/mapping-overlays: add an overlay edge.
// #3220 — GET lists the organisation's active edges on one requirement.
//
// Only the overlay fields are forwarded (OVERLAY_EDGE_FIELDS). The
// platform keeps its role guard (admin or grc_engineer) and its
// validation; a 403, 409 or 400 passes through for the page to show.

import { NextRequest, NextResponse } from "next/server";

import { OVERLAY_EDGE_FIELDS } from "@/lib/api/audited-under";
import { forwardJSON, noStore } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(req: NextRequest) {
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return noStore(
    await forwardJSON("/v1/mapping-overlays", {
      method: "POST",
      jsonBody: pickBody(body, OVERLAY_EDGE_FIELDS),
    }),
  );
}

// An uploaded framework's slug is "org-" plus its name of up to 200
// characters, letters and digits of any script (internal/frameworkimport). The
// value is only ever query-encoded, so length is the one thing to bound.
const MAX_SLUG_CHARS = 204;

export async function GET(req: Request) {
  const sp = new URL(req.url).searchParams;
  const framework = sp.get("framework") ?? "";
  const requirement = sp.get("requirement") ?? "";
  if (!framework || [...framework].length > MAX_SLUG_CHARS || !requirement) {
    return NextResponse.json(
      { error: "framework and requirement are required" },
      { status: 400 },
    );
  }
  const qs = new URLSearchParams({ framework, requirement, status: "active" });
  return noStore(await forwardJSON(`/v1/mapping-overlays?${qs.toString()}`));
}
