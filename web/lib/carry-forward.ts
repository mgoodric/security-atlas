// #3254 — what a superseding upload leaves on the old control, and where
// the UI sends people to carry it forward. The web has no carry-forward
// action of its own: it is POST /v1/controls/{id}/carry-forward, by API or
// CLI, documented on the published docs site.

/** The CLI reference's carry-forward section (docs-site/docs/cli.md). */
export const CARRY_FORWARD_DOCS_URL =
  "https://mgoodric.github.io/security-atlas/cli/#carry-a-superseded-controls-links-to-its-successor" as const;

/** The upload response's `links_left_behind`. */
export interface LinksLeftBehind {
  owners: number;
  risks: number;
  exceptions: number;
  carry_forward_path: string;
}

/** "1 owner link, 2 risk links", or "" when nothing stayed. */
export function leftBehindSummary(left: LinksLeftBehind): string {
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
