// #3232 - forwards the device page's decision (deny) to the platform.

import { forwardDeviceDecision } from "@/lib/auth/device-approval";

export async function POST(request: Request) {
  return forwardDeviceDecision(request, "deny");
}
