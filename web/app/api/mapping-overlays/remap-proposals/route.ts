// #3329 — BFF for GET /v1/mapping-overlays/remap-proposals: the
// organisation's own mappings left on an earlier SCF release.

import { forwardJSON, noStore } from "@/lib/api/bff";

export async function GET() {
  return noStore(await forwardJSON(`/v1/mapping-overlays/remap-proposals`));
}
