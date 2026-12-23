// #3215 — BFF for GET /v1/controls/unmapped.

import { forwardJSON } from "@/lib/api/bff";

export async function GET() {
  return forwardJSON("/v1/controls/unmapped", { method: "GET" });
}
