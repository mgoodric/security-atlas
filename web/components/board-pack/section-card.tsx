// Slice 043 — one section of a board pack.
//
// Renders the section title with a `§ NN` marker, the approval-status
// badge, the structured data (per section: posture tiles / risk table /
// coverage trend / findings / operational tiles / investment panel /
// asks list), the editable narrative textarea (draft only), the operator
// inputs (the three operator-entered sections only), and Save + Approve
// buttons. Approve + Save are role-gated (AC-3): a non-approver caller
// sees the section read-only with a "requires approver" notice.
//
// A PUBLISHED pack renders the section frozen — no textarea, no buttons,
// just the templated/override text and the structured data (AC-7).

"use client";

import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APIError } from "@/lib/api/base";
import {
  approveBoardPackSection,
  BoardPack,
  BoardPackSection,
  BoardPackSectionInputs,
  updateBoardPackSection,
} from "@/lib/api/board";
import { cn } from "@/lib/utils";

import { HumanAuthoredBadge, TemplatedBadge } from "./templated-badge";
import { TONE_CHIP } from "./tone";

type SectionCardProps = {
  index: number;
  packID: string;
  section: BoardPackSection;
  // Names the section as rendered here; approval sends it back.
  contentHash: string;
  // Called when an approval is refused because the section changed.
  onStale: () => void;
  isPublished: boolean;
  canApprove: boolean;
  onMutated: (pack: BoardPack) => void;
  children?: React.ReactNode;
};

// Sections where the operator types structured numbers into the section
// inputs (slice 032 decisions D3 + D5).
const OPERATOR_INPUT_SECTIONS = new Set([
  "operational_metrics",
  "investment",
  "coverage_trend",
]);

// The "asks" section is freeform human-authored — no template, no AI
// (AC-5). It still uses the same approve gate.
const HUMAN_AUTHORED_SECTIONS = new Set(["asks"]);

export function SectionCard({
  index,
  packID,
  section,
  contentHash,
  onStale,
  isPublished,
  canApprove,
  onMutated,
  children,
}: SectionCardProps) {
  const [overrideText, setOverrideText] = useState(section.override_text);
  const [inputs, setInputs] = useState<BoardPackSectionInputs>({});
  // A refetched section replaces the textarea unless it holds unsaved edits.
  const [serverText, setServerText] = useState(section.override_text);
  if (serverText !== section.override_text) {
    setServerText(section.override_text);
    if (overrideText === serverText) setOverrideText(section.override_text);
  }
  const unsaved =
    overrideText !== section.override_text || Object.keys(inputs).length > 0;
  // A change can withdraw an approval, here or through a derived section.
  const [wasApproved, setWasApproved] = useState(section.approved);
  if (section.approved && !wasApproved) setWasApproved(true);

  const save = useMutation({
    mutationFn: () =>
      updateBoardPackSection(packID, section.key, {
        override_text: overrideText,
        inputs: Object.keys(inputs).length > 0 ? inputs : undefined,
      }),
    onSuccess: (pack) => {
      setInputs({});
      onMutated(pack);
    },
  });

  const approve = useMutation({
    mutationFn: () => approveBoardPackSection(packID, section.key, contentHash),
    onSuccess: onMutated,
    onError: (err) => {
      if (err instanceof APIError && err.status === 409) onStale();
    },
  });

  const isHumanAuthored = HUMAN_AUTHORED_SECTIONS.has(section.key);
  const showInputs = OPERATOR_INPUT_SECTIONS.has(section.key);
  const effectiveText = section.override_text || section.templated_text;

  return (
    <section
      className="mb-6 rounded-2xl border border-border bg-card p-7"
      data-testid={`section-card-${section.key}`}
    >
      <header className="mb-5 flex items-baseline justify-between">
        <div className="flex items-baseline gap-2">
          <span className="font-mono text-xs text-muted-foreground">
            § {String(index).padStart(2, "0")}
          </span>
          <h2 className="text-xl font-semibold tracking-tight">
            {section.title}
          </h2>
        </div>
        <Badge
          variant={section.approved ? "outline" : "secondary"}
          className={cn(
            "rounded text-[10px] font-semibold uppercase tracking-wider",
            section.approved && TONE_CHIP.pass,
          )}
          data-testid={`section-status-${section.key}`}
        >
          {section.approved ? "approved" : "not approved"}
        </Badge>
      </header>

      {wasApproved && !section.approved && (
        <Alert
          className="mb-5"
          data-testid={`section-reapproval-${section.key}`}
        >
          <AlertTitle>New approval needed</AlertTitle>
          <AlertDescription>
            This section changed after it was approved. Review it and approve it
            again before publishing.
          </AlertDescription>
        </Alert>
      )}

      {children && <div className="mb-5">{children}</div>}

      <div className="rounded-lg border border-border bg-muted p-5">
        <div className="mb-3 flex items-center justify-between">
          {isHumanAuthored ? <HumanAuthoredBadge /> : <TemplatedBadge />}
          {section.approved && (
            <span className="text-xs text-muted-foreground">approved</span>
          )}
        </div>
        {isPublished || !canApprove ? (
          <p className="whitespace-pre-wrap text-[15px] leading-relaxed text-foreground">
            {effectiveText || (
              <span className="italic text-muted-foreground">
                No narrative recorded.
              </span>
            )}
          </p>
        ) : (
          <textarea
            className="min-h-28 w-full rounded-md border border-border bg-card p-2 text-sm"
            value={overrideText}
            placeholder={section.templated_text}
            onChange={(e) => setOverrideText(e.target.value)}
            data-testid={`section-narrative-${section.key}`}
          />
        )}
      </div>

      {!isPublished && canApprove && showInputs && (
        <OperatorInputs
          sectionKey={section.key}
          inputs={inputs}
          setInputs={setInputs}
        />
      )}

      {!isPublished && !canApprove && (
        <Alert className="mt-4" data-testid={`approver-gate-${section.key}`}>
          <AlertTitle>Read-only view</AlertTitle>
          <AlertDescription>
            Editing and approving sections requires the approver role.
          </AlertDescription>
        </Alert>
      )}

      {!isPublished && canApprove && (
        <div className="mt-4 flex gap-2 print:hidden">
          <Button
            variant="outline"
            size="sm"
            disabled={save.isPending}
            onClick={() => save.mutate()}
            data-testid={`save-section-${section.key}`}
          >
            {save.isPending ? "Saving…" : "Save section"}
          </Button>
          <Button
            size="sm"
            disabled={
              approve.isPending || save.isPending || section.approved || unsaved
            }
            onClick={() => approve.mutate()}
            data-testid={`approve-section-${section.key}`}
          >
            {section.approved
              ? "Approved"
              : approve.isPending
                ? "Approving…"
                : "Approve section"}
          </Button>
          {unsaved && (
            <span
              className="self-center text-xs text-muted-foreground"
              data-testid={`section-unsaved-${section.key}`}
            >
              Save your changes before approving.
            </span>
          )}
        </div>
      )}

      {(save.isError || approve.isError) && (
        <Alert variant="destructive" className="mt-4">
          <AlertTitle>Action failed</AlertTitle>
          <AlertDescription>
            {save.error instanceof APIError
              ? save.error.message
              : approve.error instanceof APIError
                ? approve.error.message
                : "Unexpected error."}
          </AlertDescription>
        </Alert>
      )}
    </section>
  );
}

function OperatorInputs({
  sectionKey,
  inputs,
  setInputs,
}: {
  sectionKey: string;
  inputs: BoardPackSectionInputs;
  setInputs: (i: BoardPackSectionInputs) => void;
}) {
  type InputField = { key: keyof BoardPackSectionInputs; label: string };
  const fields: InputField[] =
    sectionKey === "investment"
      ? [{ key: "spend_usd", label: "Security spend this quarter ($)" }]
      : sectionKey === "coverage_trend"
        ? [
            {
              key: "baseline_coverage_pct",
              label: "Prior-quarter coverage baseline (%)",
            },
          ]
        : [
            { key: "phishing_pass_rate_pct", label: "Phishing pass rate (%)" },
            { key: "p1_patch_median_days", label: "P1 patch median (days)" },
            { key: "incident_count", label: "Incident count" },
            { key: "vendor_reviews_on_time", label: "Vendor reviews on time" },
            { key: "vendor_reviews_total", label: "Vendor reviews total" },
          ];

  return (
    <div
      className="mt-4 space-y-2 rounded-md bg-muted p-3"
      data-testid={`operator-inputs-${sectionKey}`}
    >
      <p className="text-xs font-medium text-muted-foreground">
        Operator-entered (no automated connector for v1)
      </p>
      <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
        {fields.map((f) => (
          <div key={f.key} className="space-y-1">
            <label className="text-xs text-muted-foreground">{f.label}</label>
            <Input
              type="number"
              value={inputs[f.key] ?? ""}
              onChange={(e) => {
                const raw = e.target.value;
                const next = { ...inputs };
                if (raw === "") {
                  delete next[f.key];
                } else {
                  next[f.key] = Number(raw);
                }
                setInputs(next);
              }}
              data-testid={`operator-input-${sectionKey}-${f.key}`}
            />
          </div>
        ))}
      </div>
    </div>
  );
}
