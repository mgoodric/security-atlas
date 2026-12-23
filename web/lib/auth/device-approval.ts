// #3232 — the BFF forwarder for device-code approval (`atlas-cli login`).

import { NextResponse } from "next/server";

import { forwardJSON } from "@/lib/api/bff";

import type { DeviceAction } from "@/lib/auth/device-decision";

// isSameOrigin refuses a decision another site asked the browser to send.
// SameSite=Lax alone does not: another port or a sibling subdomain is
// "same-site" and carries the session cookie.
//
// Sec-Fetch-Site is set by the browser and no page can change it, so it
// decides alone when present (a proxy that rewrites Host does not break
// it). Browsers omit it on plain HTTP to anything but localhost; there
// Origin must name the host the request was sent to. Neither present
// refuses.
export function isSameOrigin(headers: Headers): boolean {
  const site = headers.get("sec-fetch-site");
  if (site) return site === "same-origin";
  const origin = headers.get("origin");
  const host = headers.get("x-forwarded-host") ?? headers.get("host");
  if (!origin || !host) return false;
  try {
    return new URL(origin).host === host.toLowerCase();
  } catch {
    return false;
  }
}

export async function forwardDeviceDecision(
  request: Request,
  action: DeviceAction,
): Promise<NextResponse> {
  if (!isSameOrigin(request.headers)) {
    return NextResponse.json({ error: "cross-site request" }, { status: 403 });
  }
  const body = (await request.json().catch(() => null)) as {
    user_code?: unknown;
  } | null;
  if (typeof body?.user_code !== "string" || !body.user_code) {
    return NextResponse.json(
      { error: "user_code is required" },
      { status: 400 },
    );
  }
  return forwardJSON(`/oauth/device_authorization/${action}`, {
    method: "POST",
    jsonBody: { user_code: body.user_code },
  });
}
