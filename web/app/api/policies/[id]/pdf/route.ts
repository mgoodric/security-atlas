// #3257 — policy BFF: PDF export (binary-safe byte passthrough).
//
//   GET /api/policies/{id}/pdf -> GET /v1/policies/{id}/pdf
//
// Why a route and not the /v1 rewrite in next.config.ts: Next cuts a
// rewritten request off after 30s without a response, which is shorter than
// the platform's render deadline, so a slow render ended as a plain-text 500
// with neither the PDF nor the platform's 503.
//
// Same relay rules as the board-pack PDF route: the bytes and
// Content-Disposition pass through, and an error keeps its status and, on a
// busy or timed-out render, its Retry-After, with a line telling the user to
// try again (#3271).

import { cookies } from "next/headers";
import { NextResponse } from "next/server";

import { apiBaseURL } from "@/lib/api/base";
import { ATLAS_JWT_COOKIE } from "@/lib/auth";
import {
  pdfBusyResponse,
  rejectNonUUID,
  unlessCancelled,
  upstreamBody,
} from "@/lib/api/bff";

export async function GET(
  req: Request,
  ctx: { params: Promise<{ id: string }> },
) {
  const { id } = await ctx.params;
  const bad = rejectNonUUID({ id });
  if (bad) return bad;
  const jar = await cookies();
  const bearer = jar.get(ATLAS_JWT_COOKIE)?.value;
  if (!bearer) {
    return NextResponse.json({ error: "unauthenticated" }, { status: 401 });
  }
  return unlessCancelled(req, async () => {
    const upstream = await fetch(
      `${apiBaseURL()}/v1/policies/${encodeURIComponent(id)}/pdf`,
      {
        headers: { Authorization: `Bearer ${bearer}` },
        cache: "no-store",
        // #3281 — a closed tab cancels the render and frees its slot.
        signal: req.signal,
      },
    );
    const busy = pdfBusyResponse(upstream);
    if (busy) return busy;
    if (!upstream.ok) {
      const text = await upstream.text();
      const headers: Record<string, string> = {
        "Content-Type": "application/json",
      };
      const ra = upstream.headers.get("Retry-After");
      if (ra) headers["Retry-After"] = ra;
      return new NextResponse(upstreamBody(upstream.status, text), {
        status: upstream.status,
        headers,
      });
    }
    const bytes = await upstream.arrayBuffer();
    const disposition =
      upstream.headers.get("Content-Disposition") ??
      `inline; filename="policy-${id}.pdf"`;
    return new NextResponse(bytes, {
      status: 200,
      headers: {
        "Content-Type": "application/pdf",
        "Content-Disposition": disposition,
      },
    });
  });
}
