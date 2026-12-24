// #3254, #3373 — says which owner, risk and exception links are still on a
// control's earlier versions, and the command that moves each version's.

import {
  CARRY_FORWARD_DOCS_URL,
  leftBehindSummary,
  type LinksLeftBehind,
} from "@/lib/carry-forward";

// links is optional so a body without the field renders nothing.
export function LeftBehindNotice({
  links,
}: {
  links?: LinksLeftBehind | null;
}) {
  if (!links) return null;
  const summary = leftBehindSummary(links);
  if (!summary) return null;
  return (
    <div
      role="status"
      className="max-w-md space-y-1 rounded-md border border-amber-500/50 p-3 text-xs"
      data-testid="control-left-behind"
    >
      <p>
        Still attached to earlier versions: {summary}. A tenant admin can carry
        them forward
        {links.versions.length > 1 ? ", running these in order" : ""}:
      </p>
      <ul className="space-y-1">
        {links.versions.map((v) => (
          <li key={v.control_id}>
            Version {v.version}: {leftBehindSummary(v)}
            <code className="block break-all">
              security-atlas-cli controls carry-forward {v.control_id}
            </code>
          </li>
        ))}
      </ul>
      <a
        href={CARRY_FORWARD_DOCS_URL}
        target="_blank"
        rel="noreferrer"
        className="text-primary hover:underline"
        data-testid="control-carry-forward-link"
      >
        How to carry links forward
      </a>
    </div>
  );
}
