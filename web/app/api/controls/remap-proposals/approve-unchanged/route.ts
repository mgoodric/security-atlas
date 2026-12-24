// #1778 — bulk-approve of unchanged remap proposals. One call to the
// platform's bulk endpoint (never a client-side loop of single approves);
// the platform checks the role and that the caller is a person.
// Only proposal_ids, the proposals the person was shown, is forwarded (#3437).

import { forwardJSON } from "@/lib/api/bff";
import { pickBody, readJSONObject } from "@/lib/api/control-imports-bff";

export async function POST(req: Request) {
  const body = await readJSONObject(req);
  if (body instanceof Response) return body;
  return forwardJSON(`/v1/controls/remap-proposals/approve-unchanged`, {
    method: "POST",
    jsonBody: pickBody(body, ["proposal_ids"]),
  });
}
