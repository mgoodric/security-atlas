// Slice 263 — Stage C right-pane answer editor.
//
// Closes ISC-23..ISC-25 + ISC-26..ISC-30 + ISC-31..ISC-37 +
// AC-10..AC-18 (the editor + suggestions + citations + save-to-library
// + save controls all live in this component).
//
// Surface:
//   - Question header (code + text + SCF anchor link)
//   - Suggestions panel (deterministic, AI-clean)
//   - Quick yes/no/n.a. answer-value chips
//   - Narrative textarea with 500ms debounced autosave (PATCH)
//   - Citation chips + the cite picker (the shared entity picker, #2432)
//   - Save-to-library checkbox (default OFF; AC-18)
//   - Inline retry banner above textarea on PATCH error (AC-11)

"use client";

import { useEffect, useRef, useState } from "react";

import { AISuggestPanel } from "./ai-suggest-panel";
import { CitationChips, CitationPicker } from "./citations";
import { MappingSuggestPanel } from "./mapping-suggest-panel";
import { SuggestionsPanel } from "./suggestions-panel";
import type { Answer, Citation, Question } from "./types";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { upstreamErrorMessage } from "@/lib/api/_shared";
import {
  type AnswerApproval,
  answerApproval,
} from "@/lib/questionnaire/approval";

const AUTOSAVE_DEBOUNCE_MS = 500;

interface AnswerPatchBody {
  answer_value: string;
  narrative: string;
  citations: Citation[];
  save_to_library: boolean;
  scf_anchor_id: string;
}

async function patchAnswer(
  questionnaireID: string,
  questionID: string,
  body: AnswerPatchBody,
): Promise<Answer | null> {
  const res = await fetch(
    `/api/questionnaires/${questionnaireID}/answers/${questionID}`,
    {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
  if (!res.ok) {
    const msg = await upstreamErrorMessage(res);
    throw new Error(msg);
  }
  return (await res.json().catch(() => null)) as Answer | null;
}

function normalizeCitations(raw: unknown): Citation[] {
  if (!Array.isArray(raw)) return [];
  return raw
    .filter(
      (c): c is Citation =>
        typeof c === "object" &&
        c !== null &&
        typeof (c as Citation).id === "string" &&
        typeof (c as Citation).title === "string" &&
        ((c as Citation).type === "controls" ||
          (c as Citation).type === "evidence"),
    )
    .map((c) => ({
      id: c.id,
      type: c.type,
      title: c.title,
    }));
}

function snapshot(
  answerValue: string,
  narrative: string,
  citations: Citation[],
): string {
  return JSON.stringify([
    answerValue,
    narrative,
    citations.map((c) => `${c.type}:${c.id}`),
  ]);
}

interface AnswerEditorProps {
  questionnaireID: string;
  question: Question;
  // Called on leaving a question whose approval state changed here, so the
  // list and review queue reload it.
  onApprovalChanged?: () => void;
}

export function AnswerEditor({
  questionnaireID,
  question,
  onApprovalChanged,
}: AnswerEditorProps) {
  // Local state — autosave PATCHes to the server on a debounce.
  const [answerValue, setAnswerValue] = useState(
    question.answer?.answer_value ?? "",
  );
  const [narrative, setNarrative] = useState(question.answer?.narrative ?? "");
  const [citations, setCitations] = useState<Citation[]>(
    normalizeCitations(question.answer?.citations ?? []),
  );
  const [saveToLibrary, setSaveToLibrary] = useState(false); // AC-18 default OFF
  const [saveError, setSaveError] = useState<string | null>(null);
  const [savedAt, setSavedAt] = useState<string | null>(null);
  const [currentAnchorID, setCurrentAnchorID] = useState(
    question.scf_anchor_id,
  );
  const [needsMapping, setNeedsMapping] = useState(question.needs_mapping);

  // What the server holds, to tell unsaved edits apart.
  const [stored, setStored] = useState(() =>
    snapshot(answerValue, narrative, citations),
  );
  const unsaved = stored !== snapshot(answerValue, narrative, citations);
  // Hash of the last save since an AI draft was made, else null.
  const [savedHash, setSavedHash] = useState<string | null>(null);

  const [approval, setApproval] = useState<AnswerApproval>(
    answerApproval(question.answer),
  );
  const approvalChangedRef = useRef(false);
  function updateApproval(next: AnswerApproval): void {
    if (next === approval) return;
    approvalChangedRef.current = true;
    setApproval(next);
  }
  useEffect(
    () => () => {
      if (!approvalChangedRef.current) return;
      approvalChangedRef.current = false;
      onApprovalChanged?.();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [question.id],
  );

  // When the selected question changes, reset local state to match.
  // The set-state-in-effect rule (react-hooks/set-state-in-effect)
  // requires that synchronous setState from inside an effect body be
  // queued through an external scheduler — we use a 0-delay setTimeout
  // matching slice 223's TenantSwitcher pattern.
  useEffect(() => {
    const t = setTimeout(() => {
      setAnswerValue(question.answer?.answer_value ?? "");
      setNarrative(question.answer?.narrative ?? "");
      setCitations(normalizeCitations(question.answer?.citations ?? []));
      setSaveToLibrary(false);
      setApproval(answerApproval(question.answer));
      setSaveError(null);
      setSavedAt(null);
      setCurrentAnchorID(question.scf_anchor_id);
      setNeedsMapping(question.needs_mapping);
      setStored(
        snapshot(
          question.answer?.answer_value ?? "",
          question.answer?.narrative ?? "",
          normalizeCitations(question.answer?.citations ?? []),
        ),
      );
      setSavedHash(null);
      dirtyRef.current = false;
    }, 0);
    return () => clearTimeout(t);
  }, [
    question.id,
    question.answer,
    question.needs_mapping,
    question.scf_anchor_id,
  ]);

  // Autosave: debounced PATCH on narrative/answerValue/citations changes.
  // We do NOT autosave save_to_library — that's an explicit toggle
  // intent that should ride the next save.
  const dirtyRef = useRef(false);
  useEffect(() => {
    // Skip the initial mount (state matches the seed; nothing to save).
    if (!dirtyRef.current) return;
    const t = setTimeout(() => {
      void save();
    }, AUTOSAVE_DEBOUNCE_MS);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [answerValue, narrative, citations, saveToLibrary]);

  async function save(): Promise<void> {
    const body: AnswerPatchBody = {
      answer_value: answerValue,
      narrative,
      citations,
      save_to_library: saveToLibrary,
      scf_anchor_id: currentAnchorID,
    };
    try {
      const saved = await patchAnswer(questionnaireID, question.id, body);
      if (saved) updateApproval(answerApproval(saved));
      setStored(snapshot(body.answer_value, body.narrative, body.citations));
      setSavedHash(saved?.content_hash ?? null);
      setSaveError(null);
      setSavedAt(new Date().toISOString());
    } catch (err) {
      setSaveError((err as Error).message);
    }
  }

  function markDirty(): void {
    dirtyRef.current = true;
  }

  return (
    <div
      data-testid="answer-editor"
      className="flex flex-col h-full overflow-hidden"
    >
      {/* question header */}
      <div className="border-b border-border px-7 py-5">
        <div className="flex items-center gap-2 mb-3 text-xs">
          <span className="font-mono text-muted-foreground">
            {question.code}
          </span>
          {currentAnchorID ? (
            <>
              <span className="text-border">·</span>
              <span
                data-testid="answer-editor-anchor"
                className="font-mono px-1.5 py-0.5 bg-primary/10 text-primary rounded font-semibold"
              >
                SCF:{currentAnchorID}
              </span>
            </>
          ) : null}
          {question.domain ? (
            <>
              <span className="text-border">·</span>
              <span className="text-muted-foreground">{question.domain}</span>
            </>
          ) : null}
        </div>
        <h2 className="text-lg font-medium text-foreground leading-snug">
          {question.text}
        </h2>
      </div>

      <div className="overflow-y-auto flex-1 px-7 py-5 space-y-5">
        {/* AC-11 — inline retry banner above the textarea */}
        {saveError ? (
          <Alert variant="destructive" data-testid="answer-editor-save-error">
            <AlertDescription className="flex items-center justify-between gap-3">
              <span>Last save failed — {saveError}</span>
              <button
                type="button"
                data-testid="answer-editor-retry"
                onClick={() => {
                  void save();
                }}
                className="text-xs underline hover:opacity-80"
              >
                Retry
              </button>
            </AlertDescription>
          </Alert>
        ) : null}

        {needsMapping ? (
          <MappingSuggestPanel
            questionnaireID={questionnaireID}
            questionID={question.id}
            onApproved={(anchorID) => {
              setCurrentAnchorID(anchorID);
              setNeedsMapping(false);
            }}
          />
        ) : (
          <>
            {/* Suggestions panel — deterministic SCF-anchor priors (slice 155) */}
            <SuggestionsPanel
              questionnaireID={questionnaireID}
              anchor={currentAnchorID}
              onUseAnswer={(text) => {
                markDirty();
                setNarrative(text); // AC-13 REPLACE (no append)
              }}
            />

            {/* Slice 441 — AI answer suggestion (cited draft, one-click approve).
                The draft is NOT binding until the operator approves it; on approve
                the approved text becomes the stored narrative. */}
            <AISuggestPanel
              key={question.id}
              questionnaireID={questionnaireID}
              questionID={question.id}
              answerValue={answerValue}
              unsavedEdits={unsaved}
              savedHash={savedHash}
              onDrafted={() => {
                setSavedHash(null);
                updateApproval("needed");
              }}
              onApproved={(text) => {
                // The approve call already stored the text; saving it again
                // from here would send this editor's older citations.
                dirtyRef.current = false;
                setSavedHash(null);
                updateApproval("approved");
                setNarrative(text);
                setStored(snapshot(answerValue, text, citations));
              }}
            />
          </>
        )}

        {approval === "needed" ? (
          <Alert data-testid="answer-editor-needs-approval">
            <AlertDescription>
              Needs approval: this answer is not approved. Add a citation if it
              has none, then approve it in the review queue.
            </AlertDescription>
          </Alert>
        ) : approval === "approved" ? (
          <p
            data-testid="answer-editor-approved"
            className="text-xs text-muted-foreground"
          >
            Approved. Changing this answer will require a new approval.
          </p>
        ) : null}

        {/* yes / no / n.a. quick chips */}
        {question.answer_type === "yes_no" ||
        question.answer_type === "yes_no_na" ? (
          <div
            data-testid="answer-editor-value-chips"
            className="flex items-center gap-2 text-xs"
          >
            <span className="text-muted-foreground">Answer:</span>
            {["yes", "no", "n.a."].map((v) => (
              <button
                key={v}
                type="button"
                data-testid={`answer-value-${v}`}
                onClick={() => {
                  markDirty();
                  setAnswerValue(v);
                }}
                className={`px-3 py-1 rounded-md text-sm font-medium border transition-colors ${
                  answerValue === v
                    ? "bg-primary/10 text-primary border-primary"
                    : "bg-card text-foreground border-border hover:bg-muted/40"
                }`}
              >
                {v}
              </button>
            ))}
          </div>
        ) : null}

        {/* narrative textarea */}
        <div>
          <label
            htmlFor="answer-narrative"
            className="block text-xs font-medium text-muted-foreground mb-1"
          >
            Narrative answer
          </label>
          <textarea
            id="answer-narrative"
            data-testid="answer-editor-narrative"
            value={narrative}
            onChange={(e) => {
              markDirty();
              setNarrative(e.target.value);
            }}
            placeholder="Narrative answer with citations to evidence and policies. The operator writes this directly — no AI drafting."
            className="w-full min-h-36 p-3 text-sm border border-border rounded-md bg-card focus:outline-none focus:ring-2 focus:ring-ring"
          />
        </div>

        {/* citations */}
        <div>
          <div className="mb-1">
            <span className="text-[11px] uppercase tracking-wider font-medium text-muted-foreground">
              Citations
            </span>
          </div>
          <CitationPicker
            id={`citation-picker-${question.id}`}
            onPick={(c) => {
              if (citations.some((x) => x.id === c.id && x.type === c.type))
                return;
              markDirty();
              setCitations([...citations, c]);
            }}
          />
          <CitationChips
            citations={citations}
            onRemove={(c) => {
              markDirty();
              setCitations(
                citations.filter((x) => !(x.id === c.id && x.type === c.type)),
              );
            }}
          />
        </div>

        {/* save-to-library + save status */}
        <div className="flex items-center justify-between gap-4 pt-1 border-t border-border">
          <label
            data-testid="answer-editor-save-to-library"
            className="inline-flex items-center gap-2 text-xs text-muted-foreground cursor-pointer"
          >
            <input
              type="checkbox"
              checked={saveToLibrary}
              onChange={(e) => {
                markDirty();
                setSaveToLibrary(e.target.checked);
              }}
              data-testid="answer-editor-save-to-library-checkbox"
              className="rounded border-border"
            />
            Save as canonical for SCF:{currentAnchorID || "—"}
          </label>
          <span className="text-xs text-muted-foreground">
            {savedAt ? `Saved · ${new Date(savedAt).toLocaleTimeString()}` : ""}
          </span>
        </div>
      </div>
    </div>
  );
}
