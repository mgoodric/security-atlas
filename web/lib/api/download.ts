// The browser-side fetch behind a "download this file" button (#3255).
// Only the file asked for comes back as a Blob; anything else throws, so
// the caller never saves an error page or an empty body as the file.

import { APIError } from "./base";
import { pdfExportErrorMessage, upstreamAPIError } from "./_shared";

export const SIGNED_OUT_MESSAGE = "Your session has expired. Sign in again.";

export const DOWNLOAD_FAILED_MESSAGE =
  "The download failed. Try again; if it keeps failing, ask your administrator to check the platform logs.";

/**
 * Fetches `url` and returns its body when it answers 200 with a non-empty
 * `contentType`. A 401 or a redirect to the sign-in page throws
 * `APIError(401)`; any other non-2xx throws an APIError with the status
 * and message (and the code, for a non-PDF). A response that is not the file (another redirect or
 * type, an empty body, a body that breaks partway) throws a plain Error.
 */
export async function fetchDownload(
  url: string,
  contentType: string,
  init?: RequestInit,
): Promise<Blob> {
  const res = await fetch(url, init);
  // With the session cookie gone the web proxy redirects to /login, which
  // fetch follows to a 200 HTML page. This comes before the status check: a
  // followed POST is re-sent to /login, whatever that then answers.
  const signedOut =
    res.status === 401 ||
    (res.redirected && new URL(res.url).pathname === "/login");
  if (signedOut) throw new APIError(401, SIGNED_OUT_MESSAGE);
  if (!res.ok) {
    // A busy PDF render says to try again, not the status line (#3271).
    if (contentType === "application/pdf") {
      throw new APIError(res.status, await pdfExportErrorMessage(res));
    }
    throw await upstreamAPIError(res);
  }
  const type = res.headers.get("Content-Type") ?? "";
  if (res.redirected || !type.includes(contentType)) {
    throw new Error(DOWNLOAD_FAILED_MESSAGE);
  }
  const blob = await res.blob().catch(() => null);
  if (!blob?.size) throw new Error(DOWNLOAD_FAILED_MESSAGE);
  return blob;
}
