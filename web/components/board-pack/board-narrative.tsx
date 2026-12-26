// The approved board narrative a pack copied in when it was generated (#3444).
// Read-only here: it is edited and approved on the narrative page.

import Link from "next/link";

import { Badge } from "@/components/ui/badge";
import {
  BoardPackNarrative,
  narrativeAttribution,
  narrativeFiguresNote,
} from "@/lib/api/board";

import { TONE_CHIP } from "./tone";

export function BoardNarrative({
  sections,
  staleKeys,
  periodEnd,
}: {
  sections: BoardPackNarrative[];
  staleKeys: string[];
  periodEnd: string;
}) {
  return (
    <section
      className="mb-6 rounded-2xl border border-border bg-card p-7"
      data-testid="board-narrative"
    >
      <h2 className="mb-5 text-xl font-semibold tracking-tight">
        Board narrative
      </h2>
      <div className="space-y-6">
        {sections.map((n) => (
          <div key={n.key} data-testid={`board-narrative-${n.key}`}>
            <div className="flex items-baseline justify-between gap-3">
              <h3 className="font-semibold">{n.title}</h3>
              {staleKeys.includes(n.key) && (
                <Badge
                  variant="outline"
                  className={TONE_CHIP.warning}
                  data-testid="board-narrative-stale"
                >
                  Out of date
                </Badge>
              )}
            </div>
            <p className="text-xs text-muted-foreground">
              {narrativeAttribution(n)}
            </p>
            <p className="text-xs text-muted-foreground">
              {narrativeFiguresNote(n)}
            </p>
            <p className="mt-2 whitespace-pre-wrap text-[15px] leading-relaxed">
              {n.text}
            </p>
            {n.sources?.length ? (
              <ol className="mt-2 text-xs text-muted-foreground">
                {n.sources.map((source, i) => (
                  <li key={i}>
                    [{i + 1}] {source}
                  </li>
                ))}
              </ol>
            ) : null}
          </div>
        ))}
      </div>
      <p className="mt-5 text-xs text-muted-foreground print:hidden">
        <Link
          href={`/board-packs/narrative?period_end=${encodeURIComponent(
            periodEnd,
          )}`}
          className="underline"
        >
          Open the board narrative page
        </Link>
      </p>
    </section>
  );
}
