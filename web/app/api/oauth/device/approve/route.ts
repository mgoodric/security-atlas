// #3232 - forwards the device page's decision (approve) to the platform.

import { forwardDeviceDecision } from "@/lib/auth/device-approval";

export async function POST(request: Request) {
  return forwardDeviceDecision(request, "approve");
}
