// Slice 060 — POST /api/admin/credentials/{id}/rotate (proxy to slice 034).
//
// Rotate returns the successor's bearer_token plaintext + the predecessor's
// retirement deadline. Same write-once contract as Issue: the BFF passes
// the bearer through ONCE. The frontend shows it, the user copies it, and
// no part of the system retains it after the response leaves the browser.

import { cookies } from "next/headers";
import { NextResponse } from "next/server";

import { rotateAdminCredential } from "@/lib/api/admin";
import { ATLAS_JWT_COOKIE } from "@/lib/auth";
import { SEGMENT, rejectUnsafeSegment } from "@/lib/api/bff";

export async function POST(
  _req: Request,
  { params }: { params: Promise<{ id: string }> },
) {
  const { id } = await params;
  const bad = rejectUnsafeSegment({ id }, SEGMENT.credentialID);
  if (bad) return bad;
  const jar = await cookies();
  const bearer = jar.get(ATLAS_JWT_COOKIE)?.value;
  if (!bearer) {
    return NextResponse.json({ error: "unauthenticated" }, { status: 401 });
  }
  try {
    const rotated = await rotateAdminCredential(bearer, id);
    return NextResponse.json(rotated);
  } catch (err) {
    const e = err as { status?: number; message?: string };
    // #3391: no status means no readable answer came from the platform, so
    // the key may or may not have been rotated.
    return NextResponse.json(
      {
        error: e.message ?? "upstream error",
        ...(e.status === undefined && { unconfirmed: true }),
      },
      { status: e.status ?? 500 },
    );
  }
}
