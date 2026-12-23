// The OSCAL signed-bundle export (slice 457) as both the audit-periods
// list and the period page offer it: the labels, the failure messages and
// the file name. `oscal-export-button.tsx` is the action itself.
//
// The export is a fetch of the BFF download route
// (`web/app/api/audits/[id]/oscal-export/route.ts`), not a native link,
// so a refusal shows as a message instead of a download the browser
// fails (#3212).

import { APIError } from "@/lib/api/base";

/**
 * Test-id token surfaced on the per-frozen-period export button on
 * the list. Pinned by
 * `oscal-export.test.ts`.
 */
export const OSCAL_EXPORT_DOWNLOAD_TESTID = "audits-oscal-export-download";

/**
 * Test-id token on the toolbar note that points operators at the
 * per-row export button (the list-level home of the action).
 */
export const OSCAL_EXPORT_TOOLBAR_TESTID = "audits-oscal-export-toolbar";

/**
 * Visible label on the export button. Sentence-cased action
 * verb ("Export OSCAL bundle") — the affordance the slice-217 disclosure
 * promised, now live.
 */
export const OSCAL_EXPORT_DOWNLOAD_LABEL = "Export OSCAL bundle";

/**
 * Toolbar note copy. Frozen periods carry a per-row export button; the
 * note tells the operator where the action lives. Names the capability
 * ("frozen period"), not a slice number (slice 184 D3 precedent).
 */
export const OSCAL_EXPORT_TOOLBAR_NOTE =
  "Export the signed OSCAL bundle (SSP/AP/AR/POA&M) from any frozen period below.";

/**
 * Builds the deterministic download filename for a period's OSCAL signed
 * bundle — `oscal-bundle-<period-id>-<frozen-date>.json` (or, when the
 * frozen date is absent/malformed, `oscal-bundle-<period-id>.json`).
 *
 * This MIRRORS the server-side `downloadFilename`/`frozenDate` logic in
 * `internal/api/oscalexport/handler.go`. The bundle is saved from a blob
 * URL, so the server's `Content-Disposition` filename is not applied; the
 * anchor's `download` attribute carries this value instead.
 *
 * `frozenAt` is the period's RFC-3339 freeze horizon (the `frozen_at`
 * wire field); only its leading `YYYY-MM-DD` is used, and a malformed /
 * empty value omits the date segment rather than guessing one.
 */
export function oscalExportDownloadFilename(
  periodID: string,
  frozenAt: string | null | undefined,
): string {
  const date = frozenDateSegment(frozenAt);
  return date
    ? `oscal-bundle-${periodID}-${date}.json`
    : `oscal-bundle-${periodID}.json`;
}

/**
 * Extracts the leading `YYYY-MM-DD` from an RFC-3339 timestamp. Returns
 * `""` when the input is empty/absent or does not start with a 10-char
 * date with hyphens at positions 4 and 7 — the caller then omits the date
 * segment. Mirrors `frozenDate` in the Go handler.
 */
function frozenDateSegment(frozenAt: string | null | undefined): string {
  if (!frozenAt || frozenAt.length < 10) return "";
  const date = frozenAt.slice(0, 10);
  if (date[4] !== "-" || date[7] !== "-") return "";
  if (/[ :TZ]/.test(date)) return "";
  return date;
}

/** The platform's stable `code` on the 404 for a period that is not
 *  there (or is another tenant's); `CodePeriodNotFound` in
 *  internal/api/oscalexport. Any other 404 from the export route means
 *  the route itself is not mounted: the OSCAL bridge isn't running. */
export const PERIOD_NOT_FOUND_CODE = "audit_period_not_found";

export const OSCAL_UNAVAILABLE_MESSAGE =
  "OSCAL export isn't available on this deployment: the OSCAL bridge isn't running.";

/** True when an export failure means the OSCAL bridge is absent rather
 *  than the export being refused for this period. */
export function isOscalBridgeUnavailable(err: unknown): boolean {
  if (!(err instanceof APIError)) return false;
  if (err.status === 404) return err.code !== PERIOD_NOT_FOUND_CODE;
  return err.status === 502 || err.status === 503;
}

export function oscalExportErrorMessage(err: unknown): string {
  if (isOscalBridgeUnavailable(err)) return OSCAL_UNAVAILABLE_MESSAGE;
  if (err instanceof APIError) {
    return `Could not export the OSCAL bundle: ${err.message}`;
  }
  return "Could not export the OSCAL bundle.";
}
