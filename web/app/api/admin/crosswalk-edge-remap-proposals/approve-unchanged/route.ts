// #3329 — BFF for
// POST /v1/admin/crosswalk-edge-remap-proposals/approve-unchanged: one call
// to the platform's bulk endpoint, which admits super-admins only.
// Only proposals, the ids and content digests the person was shown, is
// forwarded (#3437).

import { forwardJSON } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(req: Request) {
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return forwardJSON(
    `/v1/admin/crosswalk-edge-remap-proposals/approve-unchanged`,
    {
      method: "POST",
      jsonBody: pickBody(body, ["proposals"]),
    },
  );
}
