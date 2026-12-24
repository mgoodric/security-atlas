// #3385 — the finding rules the panel mirrors. The platform enforces them.

import type { AuditNote, FindingSeverity } from "@/lib/api/audit";

export const SEVERITIES: FindingSeverity[] = ["P0", "P1", "P2", "P3"];

/** A finding is a shared top-level note; replies and private notes are not. */
export function isFinding(note: AuditNote): boolean {
  return !note.parent_note_id && note.visibility === "shared";
}

/** Lowering a severity (P0 to P2, say) needs a reason. */
export function isLowering(
  from: FindingSeverity | undefined,
  to: FindingSeverity,
): boolean {
  return (
    from !== undefined && SEVERITIES.indexOf(to) > SEVERITIES.indexOf(from)
  );
}

/** A closed finding takes a rating only while it has none. */
export function canRate(state: {
  severity?: FindingSeverity;
  closed_at?: string;
}): boolean {
  return !state.closed_at || !state.severity;
}
