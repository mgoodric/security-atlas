// #3219 — the shared body of the framework upload and preview BFFs.
//
// The multipart body is re-posted verbatim; the platform's size, row and
// column caps and its column recognition are the single source of truth.

import { type NextRequest, NextResponse } from "next/server";

import { forwardMultipart } from "@/lib/api/bff";
import { parseBoundedForm, readBoundedUpload } from "@/lib/api/upload";

// Mirrors frameworkimport.MaxUploadBytes (5 MiB) plus the handler's
// multipartOverhead (64 KiB).
const MAX_UPLOAD_BYTES = (5 << 20) + (64 << 10);

const NOT_MULTIPART = "request must be multipart/form-data with a file field";

export async function forwardFrameworkUpload(
  req: NextRequest,
  upstreamPath: string,
): Promise<NextResponse> {
  const read = await readBoundedUpload(req, {
    maxBytes: MAX_UPLOAD_BYTES,
    tooLarge: "the file is larger than the 5 MiB limit",
    notMultipart: NOT_MULTIPART,
  });
  if (!read.ok) return read.response;
  const form = await parseBoundedForm(read.upload);
  if (!form) {
    return NextResponse.json({ error: NOT_MULTIPART }, { status: 400 });
  }
  return forwardMultipart(upstreamPath, form);
}
