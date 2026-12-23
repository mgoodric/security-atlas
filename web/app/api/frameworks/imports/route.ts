// #3219 — BFF for POST /v1/frameworks/imports: save a previewed upload.

import type { NextRequest } from "next/server";

import { forwardFrameworkUpload } from "./upload-form";

export function POST(req: NextRequest) {
  return forwardFrameworkUpload(req, "/v1/frameworks/imports");
}
