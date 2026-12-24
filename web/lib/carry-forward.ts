// #3254, #3373 — what replacing a control leaves on its earlier versions, and
// where the UI sends people to carry it forward. The web has no carry-forward
// action of its own: it is POST /v1/controls/{id}/carry-forward, by API or
// CLI, documented on the published docs site.

import type { components } from "@/lib/api/generated/openapi";

/** The CLI reference's carry-forward section (docs-site/docs/cli.md). */
export const CARRY_FORWARD_DOCS_URL =
  "https://mgoodric.github.io/security-atlas/cli/#carry-a-superseded-controls-links-to-its-successor" as const;

/** `links_left_behind`: what carry-forward would still move. */
export type LinksLeftBehind = components["schemas"]["LinksLeftBehind"];

/** "1 owner link, 2 risk links", or "" when nothing is left. */
export function leftBehindSummary(
  left: Pick<LinksLeftBehind, "owners" | "risks" | "exceptions">,
): string {
  return (
    [
      [left.owners, "owner"],
      [left.risks, "risk"],
      [left.exceptions, "exception"],
    ] as const
  )
    .filter(([n]) => n > 0)
    .map(([n, noun]) => `${n} ${noun} ${n === 1 ? "link" : "links"}`)
    .join(", ");
}
