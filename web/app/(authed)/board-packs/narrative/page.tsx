"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { Suspense, useRef, useState } from "react";

import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { ConfirmInline } from "@/components/ui/row-actions";
import { Skeleton } from "@/components/ui/skeleton";
import { TONE_CHIP } from "@/components/board-pack/tone";
import { APIError } from "@/lib/api/base";
import { getMe } from "@/lib/api/me";
import type { NarrativeViewModel } from "@/lib/board/narrative-ai";
import {
  NARRATIVE_SECTIONS,
  approvalBlocker,
  asSentence,
  approveSection,
  citationHref,
  generateSection,
  getNarrative,
  regenerateWarning,
  rejectSection,
  replacedEditsNote,
  shownAsApproved,
  storedText,
  withheldMessage,
  type StoredSection,
} from "@/lib/board/narrative-page";
import { pageTitle } from "@/lib/page-titles";

// #3440 — the page that reads, edits, approves and rejects the AI board
// narrative, one section at a time. Loading never generates: regeneration
// removes a section's approval. The platform decides what each caller sees
// and may do; is_tenant_admin only hides controls it would refuse.

const WARN = TONE_CHIP.warning;

function Section({
  sectionKey,
  label,
  periodEnd,
  stored,
  isAdmin,
  onChanged,
}: {
  sectionKey: string;
  label: string;
  periodEnd: string;
  stored: StoredSection | undefined;
  isAdmin: boolean;
  onChanged: () => Promise<unknown>;
}) {
  const [text, setText] = useState(stored ? storedText(stored) : "");
  // What the open confirmation says would be lost, or null when none is open.
  const [confirming, setConfirming] = useState<{
    action: "regenerate" | "reject";
    prompt: string;
  } | null>(null);
  // A changed record starts the editor again from the server and closes an
  // open confirmation, whose prompt was about the old one. The section stays
  // mounted, so focus can be put on its heading after an action.
  // The hash is part of it, so the text on screen and the hash an approval
  // sends always come from the same read.
  const version = `${stored?.record_id ?? ""}:${stored?.updated_at ?? ""}:${
    stored?.content_hash ?? ""
  }`;
  const [loaded, setLoaded] = useState(version);
  if (loaded !== version) {
    setLoaded(version);
    setText(stored ? storedText(stored) : "");
    setConfirming(null);
  }
  const [withheld, setWithheld] = useState<NarrativeViewModel | null>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const rejectRef = useRef<HTMLButtonElement>(null);
  const generateRef = useRef<HTMLButtonElement>(null);

  async function changed() {
    await onChanged();
    headingRef.current?.focus();
  }

  const generate = useMutation({
    mutationFn: () => generateSection(periodEnd, sectionKey),
    onSuccess: async (vm) => {
      setWithheld(vm.status === "drafted" ? null : vm);
      if (vm.status === "drafted") await changed();
      else headingRef.current?.focus();
    },
  });
  // The variable is whether the text had unsaved edits, for the 409 message.
  const approve = useMutation<void, Error, boolean>({
    mutationFn: () =>
      approveSection(stored?.record_id ?? "", text, stored?.content_hash ?? ""),
    onSuccess: changed,
    // Changed since it was read: show what is stored now. The approver reads
    // it and approves again.
    onError: async (error) => {
      if (error instanceof APIError && error.status === 409) await changed();
    },
  });
  const reject = useMutation({
    mutationFn: () =>
      rejectSection(stored?.record_id ?? "", stored?.content_hash ?? ""),
    onSuccess: changed,
  });
  // Regenerating asks first when it would destroy something: unsaved edits, or
  // an approval the server holds now, which may be newer than the page's.
  const regenerate = useMutation({
    mutationFn: async () =>
      (await getNarrative(periodEnd)).find((s) => s.section === sectionKey),
    onSuccess: (current) => {
      const prompt = regenerateWarning(
        current?.human_approved === true,
        stored ? text !== storedText(stored) : false,
      );
      if (prompt) setConfirming({ action: "regenerate", prompt });
      else generate.mutate();
    },
  });

  // Each action starts clean, so the message shown is the latest one's.
  function start(run: () => void) {
    approve.reset();
    reject.reset();
    generate.reset();
    regenerate.reset();
    setWithheld(null);
    run();
  }

  const busy =
    generate.isPending ||
    approve.isPending ||
    reject.isPending ||
    regenerate.isPending;
  const failure =
    approve.error ?? reject.error ?? regenerate.error ?? generate.error;
  const replacedNote =
    approve.error instanceof APIError
      ? replacedEditsNote(approve.error.status, approve.variables === true)
      : "";
  const citations = stored?.citations ?? [];
  const approved = stored ? shownAsApproved(stored, text) : false;
  const edited = stored ? text !== storedText(stored) : false;
  const blocker = approvalBlocker(text, citations);
  const textId = `narrative-text-${sectionKey}`;
  const blockerId = `narrative-blocker-${sectionKey}`;

  return (
    <Card data-testid={`narrative-section-${sectionKey}`}>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          <h2
            ref={headingRef}
            tabIndex={-1}
            aria-describedby={`${textId}-state`}
          >
            {label}
          </h2>
          <Badge
            id={`${textId}-state`}
            variant="outline"
            className={approved ? TONE_CHIP.pass : WARN}
            data-testid="narrative-state"
          >
            {approved ? "Approved" : stored ? "Not approved" : "No text"}
          </Badge>
        </CardTitle>
        {stored ? (
          <CardDescription>
            AI-drafted by {stored.model_name} v{stored.model_version} (
            {stored.model_provider}).
          </CardDescription>
        ) : null}
      </CardHeader>
      <CardContent className="space-y-3">
        {stored?.cloud_routed ? (
          <Alert>
            <AlertDescription>
              This draft was generated by a cloud model.
            </AlertDescription>
          </Alert>
        ) : null}

        {!stored ? (
          <p className="text-sm text-muted-foreground">
            {isAdmin
              ? "Nothing is stored for this section and period."
              : "No approved text for this section and period."}
          </p>
        ) : isAdmin ? (
          <div className="space-y-1">
            <label htmlFor={textId} className="text-sm font-medium">
              {label} text
            </label>
            <textarea
              id={textId}
              value={text}
              rows={8}
              onChange={(e) => setText(e.target.value)}
              aria-describedby={blocker && !approved ? blockerId : undefined}
              className="w-full rounded-md border border-input bg-background p-3 text-sm"
              data-testid="narrative-text"
            />
          </div>
        ) : (
          <p
            className="text-sm break-words whitespace-pre-wrap"
            data-testid="narrative-final-text"
          >
            {stored.final_text}
          </p>
        )}

        {stored && citations.length > 0 ? (
          <div className="text-sm">
            <p className="font-medium">Cited records</p>
            <ul data-testid="narrative-citations">
              {citations.map((c) => (
                <li key={c.id} className="break-all">
                  <Link href={citationHref(c)} className="underline">
                    {c.kind} {c.id}
                  </Link>
                </li>
              ))}
            </ul>
          </div>
        ) : null}

        {isAdmin && stored?.human_approved && edited ? (
          <p className="text-sm" data-testid="narrative-edited-note">
            Your edit is not approved. The earlier approved text stays stored
            until you approve this one.
          </p>
        ) : null}
        {isAdmin && stored && !approved && blocker ? (
          <p
            id={blockerId}
            className="text-sm text-destructive"
            data-testid="narrative-blocker"
          >
            {blocker}
          </p>
        ) : null}

        {withheld ? (
          <Alert variant="destructive" data-testid="narrative-withheld">
            <AlertTitle>No new draft</AlertTitle>
            <AlertDescription>
              {stored
                ? `${asSentence(
                    withheldMessage(
                      withheld.message,
                      withheld.status === "suppressed",
                    ),
                  )} The stored text is unchanged.`
                : withheldMessage(
                    withheld.message,
                    withheld.status === "suppressed",
                  )}
            </AlertDescription>
          </Alert>
        ) : null}
        {failure ? (
          <Alert variant="destructive" data-testid="narrative-failure">
            <AlertDescription>
              {failure.message}
              {replacedNote ? ` ${replacedNote}` : null}
            </AlertDescription>
          </Alert>
        ) : null}

        {isAdmin && confirming ? (
          <ConfirmInline
            prompt={confirming.prompt}
            confirmLabel={
              confirming.action === "reject" ? "Delete the draft" : "Regenerate"
            }
            busy={busy}
            returnFocus={() =>
              confirming.action === "reject"
                ? rejectRef.current
                : generateRef.current
            }
            onCancel={() => setConfirming(null)}
            onConfirm={() => {
              setConfirming(null);
              headingRef.current?.focus();
              start(() =>
                confirming.action === "reject"
                  ? reject.mutate()
                  : generate.mutate(),
              );
            }}
            data-testid="narrative-confirm"
          />
        ) : null}

        {isAdmin && !confirming ? (
          <div className="flex flex-wrap gap-2">
            {stored && !approved ? (
              <Button
                disabled={busy || blocker !== ""}
                onClick={() => start(() => approve.mutate(edited))}
                data-testid="narrative-approve"
              >
                {approve.isPending ? "Approving…" : "Approve section"}
              </Button>
            ) : null}
            {stored && !stored.human_approved ? (
              <Button
                ref={rejectRef}
                variant="outline"
                disabled={busy}
                onClick={() =>
                  setConfirming({
                    action: "reject",
                    prompt:
                      "Rejecting deletes this draft. The generation record keeps its text.",
                  })
                }
                data-testid="narrative-reject"
              >
                Reject draft
              </Button>
            ) : null}
            <Button
              ref={generateRef}
              variant="outline"
              disabled={busy}
              onClick={() => start(() => regenerate.mutate())}
              data-testid="narrative-generate"
            >
              {generate.isPending
                ? "Generating…"
                : stored
                  ? "Regenerate"
                  : "Generate draft"}
            </Button>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}

function Narrative() {
  const router = useRouter();
  const periodEnd = useSearchParams().get("period_end") ?? "";
  const [date, setDate] = useState(periodEnd);
  const queryClient = useQueryClient();

  const meQ = useQuery({ queryKey: ["me"], queryFn: getMe });
  const isAdmin = meQ.data?.is_tenant_admin === true;
  const sectionsQ = useQuery({
    queryKey: ["board-narrative", periodEnd],
    queryFn: () => getNarrative(periodEnd),
    enabled: periodEnd !== "",
    retry: false,
  });
  const reload = () =>
    queryClient.invalidateQueries({
      queryKey: ["board-narrative", periodEnd],
    });

  return (
    <PageShell
      width="reading"
      data-testid="board-narrative-page"
      title={pageTitle("/board-packs/narrative")}
      subtitle="AI-drafted summaries for the board. Each section is checked and approved on its own; nothing is approved automatically."
    >
      <Alert data-testid="narrative-in-pack">
        <AlertDescription>
          A board pack includes the text approved for its period end when the
          pack is generated. Approving or changing text here does not update a
          pack that already exists.{" "}
          <Link href="/board-packs" className="underline">
            Back to board packs
          </Link>
        </AlertDescription>
      </Alert>

      <form
        className="flex flex-wrap items-end gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (date) {
            router.replace(
              `/board-packs/narrative?period_end=${encodeURIComponent(date)}`,
            );
          }
        }}
      >
        <div className="space-y-1">
          <label htmlFor="narrative-period" className="text-sm font-medium">
            Period end
          </label>
          <Input
            id="narrative-period"
            type="date"
            required
            value={date}
            onChange={(e) => setDate(e.target.value)}
            className="w-48"
            data-testid="narrative-period"
          />
        </div>
        <Button type="submit" data-testid="narrative-load">
          Show narrative
        </Button>
      </form>

      {meQ.isError ? (
        <Alert variant="destructive" data-testid="narrative-me-error">
          <AlertTitle>Could not check what you may do</AlertTitle>
          <AlertDescription>
            {meQ.error.message} Reload the page to try again.
          </AlertDescription>
        </Alert>
      ) : null}
      {periodEnd && (sectionsQ.isLoading || meQ.isLoading) ? (
        <Skeleton className="h-32 w-full" />
      ) : null}
      {sectionsQ.isError ? (
        <Alert variant="destructive" data-testid="narrative-load-error">
          <AlertTitle>Could not load the narrative</AlertTitle>
          <AlertDescription>{sectionsQ.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {sectionsQ.data && meQ.data
        ? NARRATIVE_SECTIONS.map(({ key, label }) => {
            const stored = sectionsQ.data.find((s) => s.section === key);
            return (
              <Section
                key={`${periodEnd}:${key}`}
                sectionKey={key}
                label={label}
                periodEnd={periodEnd}
                stored={stored}
                isAdmin={isAdmin}
                onChanged={reload}
              />
            );
          })
        : null}
    </PageShell>
  );
}

export default function BoardNarrativePage() {
  return (
    <Suspense fallback={<Skeleton className="h-32 w-full" />}>
      <Narrative />
    </Suspense>
  );
}
