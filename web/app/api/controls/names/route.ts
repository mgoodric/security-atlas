import { getControlNames } from "@/lib/api/control-names";

import { dashboardProxy } from "../../dashboard/proxy";

// #3344 — server-side proxy for GET /v1/controls/names.

export function GET() {
  return dashboardProxy((bearer) => getControlNames(bearer));
}
