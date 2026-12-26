// #3440 — the logic and the fetchers of the board-narrative page. Pure parts
// are kept here so the approval gate is unit-tested.

import { upstreamAPIError } from "@/lib/api/_shared";
import {
  parseGenerate,
  type NarrativeCitation,
  type NarrativeViewModel,
} from "@/lib/board/narrative-ai";

// The sections the platform drafts, in board-narrative order
// (internal/boardnarrative AIDraftedSections).
export const NARRATIVE_SECTIONS = [
  { key: "control_coverage_summary", label: "Control coverage" },
  { key: "risk_posture_summary", label: "Risk posture" },
  { key: "drift_activity_summary", label: "Control drift" },
  { key: "exception_status_summary", label: "Exception status" },
] as const;

export type StoredSection = {
  record_id: string;
  section: string;
  period_end: string;
  // Absent for a caller who sees approved sections only.
  draft?: string;
  final_text: string;
  citations: NarrativeCitation[] | null;
  human_approved: boolean;
  human_approver?: string;
  model_name: string;
  model_version: string;
  model_provider: string;
  cloud_routed: boolean;
  updated_at: string;
  // Identifies what was read; approve and reject send it back. Absent for a
  // caller who can do neither.
  content_hash?: string;
};

// The text an editor starts from.
export function storedText(s: StoredSection): string {
  return s.human_approved ? s.final_text : s.draft ?? "";
}

// A section reads as approved only while the text on screen is the approved
// text: any edit is unapproved until approved again.
export function shownAsApproved(s: StoredSection, text: string): boolean {
  return s.human_approved && text === s.final_text;
}

// An approval refused with 409 reloads the section, so the editor's unsaved
// text is gone. "" when nothing was lost.
export function replacedEditsNote(status: number, hadEdits: boolean): string {
  return status === 409 && hadEdits
    ? "Your unsaved edits were replaced by the stored text."
    : "";
}

// Anything shaped like a record id, including a mistyped one: four or more
// dash-joined groups with a digit among them.
const CITED_ID = /\b[0-9a-z]+(?:-[0-9a-z]+){3,}\b/gi;

// Why Approve is not offered for `text`, or "" when it is. Every id the text
// cites must be one the platform resolved for this draft, and it must cite at
// least one.
export function approvalBlocker(
  text: string,
  citations: NarrativeCitation[],
): string {
  if (!text.trim()) return "Write some text before approving.";
  const resolved = new Set(citations.map((c) => c.id.toLowerCase()));
  const cited = (text.match(CITED_ID) ?? []).filter((t) => /\d/.test(t));
  const unresolved = cited.filter((t) => !resolved.has(t.toLowerCase()));
  if (unresolved.length > 0) {
    return `This section cannot verify the citation ${unresolved.join(
      ", ",
    )}. Restore or remove it.`;
  }
  if (cited.length === 0) {
    return "Keep at least one of this section's citations in the text.";
  }
  return "";
}

// The withheld-draft copy says to write the section by hand. This page has no
// editor for a section with nothing stored, so that sentence is dropped, and a
// withheld draft offers a retry instead. Other messages are shown as they are.
export function withheldMessage(message: string, suppressed: boolean): string {
  const text = message.replace(/ Write the section manually[^.]*\./, "");
  return suppressed ? `${text} Try generating again.` : text;
}

// Ends text as a sentence, for the page to add another after it.
export function asSentence(text: string): string {
  return /[.!?]$/.test(text) ? text : `${text}.`;
}

// What regenerating would destroy, or "" when there is nothing to lose.
export function regenerateWarning(
  approved: boolean,
  unsavedEdits: boolean,
): string {
  const lost = [
    approved ? "removes its approval" : "",
    unsavedEdits ? "discards your unsaved edits" : "",
  ].filter(Boolean);
  return lost.length
    ? `Regenerating replaces this section and ${lost.join(" and ")}.`
    : "";
}

export function citationHref(c: NarrativeCitation): string {
  return c.kind === "control" ? `/controls/${c.id}` : `/evidence/${c.id}`;
}

export async function getNarrative(
  periodEnd: string,
): Promise<StoredSection[]> {
  const res = await fetch(
    `/api/board/narrative?period_end=${encodeURIComponent(periodEnd)}`,
    { cache: "no-store" },
  );
  if (!res.ok) throw await upstreamAPIError(res);
  return ((await res.json()) as { sections: StoredSection[] }).sections ?? [];
}

function post(path: string, body: unknown): Promise<Response> {
  return fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

// A withheld draft is an answer, not an error: the view model says why.
export async function generateSection(
  periodEnd: string,
  section: string,
): Promise<NarrativeViewModel> {
  const res = await post("/api/board/narrative/generate", {
    period_end: periodEnd,
    section,
  });
  const body: unknown = await res.json().catch(() => null);
  return parseGenerate(res.ok, res.status, body);
}

export async function approveSection(
  recordId: string,
  finalText: string,
  contentHash: string,
): Promise<void> {
  const res = await post("/api/board/narrative/approve", {
    record_id: recordId,
    final_text: finalText,
    content_hash: contentHash,
  });
  if (!res.ok) throw await upstreamAPIError(res);
}

export async function rejectSection(
  recordId: string,
  contentHash: string,
): Promise<void> {
  const res = await post("/api/board/narrative/reject", {
    record_id: recordId,
    content_hash: contentHash,
  });
  if (!res.ok) throw await upstreamAPIError(res);
}
