// #3220 — BFF for POST /v1/mapping-overlays/import. The browser sends the
// file as multipart so the shared size gate applies; the platform takes the
// file itself as the body, and applies every import rule. Its 201, 422 and
// 400 answers pass through, with each rejected row and why.

import { type NextRequest, NextResponse } from "next/server";

import { apiBaseURL } from "@/lib/api/base";
import { upstreamBody } from "@/lib/api/bff";
import { parseBoundedForm, readBoundedUpload } from "@/lib/api/upload";

// Mirrors maxImportBytes (4 MiB) plus room for the multipart framing.
const MAX_UPLOAD_BYTES = (4 << 20) + (64 << 10);

const NOT_MULTIPART = "request must be multipart/form-data with a file field";

export async function POST(req: NextRequest) {
  const read = await readBoundedUpload(req, {
    maxBytes: MAX_UPLOAD_BYTES,
    tooLarge: "the file is larger than the 4 MiB limit",
    notMultipart: NOT_MULTIPART,
  });
  if (!read.ok) return read.response;
  const file = (await parseBoundedForm(read.upload))?.get("file");
  if (!(file instanceof Blob)) {
    return NextResponse.json({ error: NOT_MULTIPART }, { status: 400 });
  }
  const yaml = /\.ya?ml$/i.test((file as File).name ?? "");
  const upstream = await fetch(
    `${apiBaseURL()}/v1/mapping-overlays/import?format=${
      yaml ? "yaml" : "csv"
    }`,
    {
      method: "POST",
      headers: {
        Authorization: `Bearer ${read.upload.bearer}`,
        "Content-Type": yaml ? "application/yaml" : "text/csv",
      },
      body: await file.arrayBuffer(),
      cache: "no-store",
    },
  );
  const text = await upstream.text();
  return new NextResponse(upstreamBody(upstream.status, text), {
    status: upstream.status,
    headers: { "Content-Type": "application/json" },
  });
}
