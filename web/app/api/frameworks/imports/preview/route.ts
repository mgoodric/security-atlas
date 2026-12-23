// #3219 — BFF for POST /v1/frameworks/imports/preview: saves nothing.

import type { NextRequest } from "next/server";

import { forwardFrameworkUpload } from "../upload-form";

export function POST(req: NextRequest) {
  return forwardFrameworkUpload(req, "/v1/frameworks/imports/preview");
}
