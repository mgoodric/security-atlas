// #3329 — BFF for
// POST /v1/admin/crosswalk-edge-remap-proposals/approve-unchanged: one call
// to the platform's bulk endpoint, which admits super-admins only.

import { forwardJSON } from "@/lib/api/bff";

export function POST() {
  return forwardJSON(
    `/v1/admin/crosswalk-edge-remap-proposals/approve-unchanged`,
    { method: "POST" },
  );
}
