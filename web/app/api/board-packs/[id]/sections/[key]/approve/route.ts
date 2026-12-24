// Slice 032 — board-pack BFF: approve one section of a draft pack.
//
//   POST /api/board-packs/{id}/sections/{key}/approve
//     -> POST /v1/board-packs/{id}/sections/{key}/approve
//
// Sets the per-section approval flag. The publish gate (decision D6)
// requires every section approved. Approving a section on a published
// pack returns 409 — forwarded verbatim.

import { forwardJSON, rejectNonUUID, rejectUnsafeSegment } from "@/lib/api/bff";

const SECTION_KEYS: ReadonlySet<string> = new Set([
  "posture",
  "top_risks",
  "coverage_trend",
  "open_findings",
  "vendor_burndown",
  "operational_metrics",
  "investment",
  "asks",
]);

export async function POST(
  req: Request,
  ctx: { params: Promise<{ id: string; key: string }> },
) {
  const { id, key } = await ctx.params;
  const bad =
    rejectNonUUID({ id }) ?? rejectUnsafeSegment({ key }, SECTION_KEYS);
  if (bad) return bad;
  // content_hash names the section the approver was shown; the platform
  // refuses an approval without it.
  const body = (await req.json().catch(() => null)) as {
    content_hash?: unknown;
  } | null;
  return forwardJSON(
    `/v1/board-packs/${encodeURIComponent(id)}/sections/${encodeURIComponent(
      key,
    )}/approve`,
    { method: "POST", jsonBody: { content_hash: body?.content_hash ?? "" } },
  );
}
