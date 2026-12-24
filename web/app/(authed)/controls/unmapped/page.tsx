"use client";

// #3215 — the controls not mapped yet, each settled here: pick an SCF anchor
// from the control import's suggestions or a catalog search, or confirm
// with a note that no SCF control fits. Either writes a new control version.
//
// ?control=<id> opens one unanchored control, which is how "Audited under"
// links here. It also works for a control already confirmed as having no
// fit, which the list leaves out but which can still be given an anchor.
//
// Choices show only to callers the platform lets make them (admin,
// grc_engineer or approver); the platform is the gate.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useId, useRef, useState } from "react";

import {
  AnchorFitQuestion,
  type AnchorFitAnswer,
} from "@/components/control/anchor-fit-question";
import { LeftBehindNotice } from "@/components/control/left-behind-notice";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { fetchControlCoverage } from "@/lib/api/control-detail";
import { fitLabel, sourceLabel } from "@/lib/api/control-imports";
import { getMe } from "@/lib/api/me";
import { searchAnchors } from "@/lib/api/remap";
import {
  confirmNoFit,
  fetchAnchorSuggestions,
  fetchUnmappedControls,
  mapControl,
  type SettleResult,
  type UnmappedControl,
} from "@/lib/api/unmapped";
import { pageTitle } from "@/lib/page-titles";

const LIST_KEY = ["controls", "unmapped"] as const;

type Settled = { control: UnmappedControl; result: SettleResult };

export default function UnmappedControlsPage() {
  return (
    <Suspense fallback={<Skeleton className="h-40 w-full" />}>
      <UnmappedControls />
    </Suspense>
  );
}

function UnmappedControls() {
  const linked = useSearchParams().get("control");
  const qc = useQueryClient();
  const listQ = useQuery({
    queryKey: LIST_KEY,
    queryFn: fetchUnmappedControls,
    retry: false,
  });
  const meQ = useQuery({
    queryKey: ["settings-me-profile"],
    queryFn: getMe,
    staleTime: 60_000,
  });
  // Fail closed: no choice shows until /v1/me answers.
  const canWrite = meQ.data?.is_approver === true;
  const [open, setOpen] = useState<string | null>(linked);
  const [settled, setSettled] = useState<Settled[]>([]);

  const done = new Set(settled.map((s) => s.control.id));
  const left = (listQ.data?.controls ?? []).filter((c) => !done.has(c.id));
  // The linked control, when the list does not hold it.
  const extra =
    linked && listQ.data && !done.has(linked)
      ? !listQ.data.controls.some((c) => c.id === linked)
      : false;

  const onSettled = (control: UnmappedControl, result: SettleResult) => {
    // The linked ID is now an old version: drop it, so a reload shows the list.
    if (linked === control.id) {
      window.history.replaceState(null, "", "/controls/unmapped");
    }
    setSettled((prev) => [...prev, { control, result }]);
    void qc.invalidateQueries({ queryKey: LIST_KEY });
  };

  return (
    <PageShell
      title={pageTitle("/controls/unmapped")}
      subtitle="Controls with no SCF anchor yet. They earn no framework credit until you pick one or confirm that no SCF control fits."
      data-testid="unmapped-page"
    >
      {listQ.isLoading ? <Skeleton className="h-40 w-full" /> : null}
      {listQ.isError ? (
        <Alert variant="destructive" data-testid="unmapped-error">
          <AlertTitle>Could not load the list</AlertTitle>
          <AlertDescription>{(listQ.error as Error).message}</AlertDescription>
        </Alert>
      ) : null}

      {settled.map((s) => (
        <SettledNotice key={s.control.id} settled={s} />
      ))}

      {extra && linked ? (
        <LinkedControl id={linked} canWrite={canWrite} onSettled={onSettled} />
      ) : null}

      {listQ.data ? (
        <>
          <p className="text-sm" data-testid="unmapped-count">
            {left.length === 1
              ? "1 control left"
              : `${left.length} controls left`}
          </p>
          {meQ.data && !canWrite ? (
            <p
              className="text-sm text-muted-foreground"
              data-testid="unmapped-read-only"
            >
              Mapping a control needs the admin, GRC engineer or approver role.
            </p>
          ) : null}
          {left.map((c) => (
            <Card key={c.id} data-testid="unmapped-control">
              <CardHeader>
                <CardTitle className="flex flex-wrap items-center justify-between gap-2 text-sm">
                  <span>
                    <span className="font-mono">{c.org_control_id}</span>{" "}
                    <Link
                      href={`/controls/${encodeURIComponent(c.id)}`}
                      className="underline underline-offset-3"
                    >
                      {c.title}
                    </Link>
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setOpen(open === c.id ? null : c.id)}
                    aria-expanded={open === c.id}
                    data-testid="unmapped-open"
                    aria-label={`${
                      open === c.id ? "Close" : "Choose"
                    } an anchor for ${c.org_control_id}`}
                  >
                    {open === c.id ? "Close" : "Choose"}
                  </Button>
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <TestedUnder control={c} />
                {open === c.id ? (
                  <Choices
                    id={c.id}
                    canWrite={canWrite}
                    onSettled={onSettled}
                  />
                ) : null}
              </CardContent>
            </Card>
          ))}
        </>
      ) : null}
    </PageShell>
  );
}

function TestedUnder({ control }: { control: UnmappedControl }) {
  if (control.tested_under.length === 0) {
    return (
      <p className="text-xs text-muted-foreground">No tested-under criteria.</p>
    );
  }
  return (
    <p
      className="flex flex-wrap items-center gap-1.5 text-xs"
      data-testid="unmapped-tested-under"
    >
      <span className="text-muted-foreground">Tested under</span>
      {control.tested_under.map((t) => (
        <Badge
          key={`${t.framework}:${t.code}`}
          variant="outline"
          className="font-mono font-normal"
        >
          {t.framework}:{t.code}
          {t.requirement_id ? null : " (not in the current version)"}
        </Badge>
      ))}
    </p>
  );
}

function LinkedControl({
  id,
  canWrite,
  onSettled,
}: {
  id: string;
  canWrite: boolean;
  onSettled: (c: UnmappedControl, r: SettleResult) => void;
}) {
  const q = useQuery({
    queryKey: ["control", id, "anchor-suggestions"],
    queryFn: () => fetchAnchorSuggestions(id),
    retry: false,
  });
  if (q.isLoading) return <Skeleton className="h-24 w-full" />;
  if (q.isError) {
    return (
      <Alert data-testid="unmapped-linked-error">
        <AlertDescription>
          {(q.error as Error).message}. This link may name an earlier version.{" "}
          <Link
            href={`/controls/${encodeURIComponent(id)}?tab=history`}
            className="underline underline-offset-3"
          >
            See the control&apos;s history
          </Link>
          .
        </AlertDescription>
      </Alert>
    );
  }
  if (!q.data) return null;
  const c = q.data.control;
  return (
    <Card data-testid="unmapped-linked">
      <CardHeader>
        <CardTitle className="text-sm">
          <span className="font-mono">{c.org_control_id}</span> {c.title}
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <TestedUnder control={c} />
        <Choices id={id} canWrite={canWrite} onSettled={onSettled} />
      </CardContent>
    </Card>
  );
}

function Choices({
  id,
  canWrite,
  onSettled,
}: {
  id: string;
  canWrite: boolean;
  onSettled: (c: UnmappedControl, r: SettleResult) => void;
}) {
  const fieldID = useId();
  const [query, setQuery] = useState("");
  const [submitted, setSubmitted] = useState("");
  const [note, setNote] = useState("");
  // The anchor picked and not yet confirmed.
  const [picked, setPicked] = useState("");
  // Counts picks, so picking the open anchor again moves focus to it too.
  const [picks, setPicks] = useState(0);
  // The button that picked, to hand focus back to on cancel.
  const pickedFrom = useRef<HTMLButtonElement | null>(null);

  const sugQ = useQuery({
    queryKey: ["control", id, "anchor-suggestions"],
    queryFn: () => fetchAnchorSuggestions(id),
    retry: false,
  });
  const release = sugQ.data?.scf_release ?? "";
  const searchQ = useQuery({
    queryKey: ["scf-anchor-search", release, submitted],
    queryFn: () => searchAnchors(release, submitted),
    enabled: release !== "" && submitted.length >= 2,
  });
  const choose = useMutation({
    mutationFn: (
      pick: { scfID: string; answer: AnchorFitAnswer } | { note: string },
    ) =>
      "scfID" in pick
        ? mapControl(id, pick.scfID, release, pick.answer)
        : confirmNoFit(id, pick.note),
    onSuccess: (result) => onSettled(sugQ.data!.control, result),
  });

  if (sugQ.isLoading) return <Skeleton className="h-24 w-full" />;
  if (sugQ.isError || !sugQ.data) {
    return (
      <Alert variant="destructive" data-testid="unmapped-suggestions-error">
        <AlertDescription>{(sugQ.error as Error)?.message}</AlertDescription>
      </Alert>
    );
  }
  const { control, candidates } = sugQ.data;

  const pickButton = (scfID: string) =>
    canWrite ? (
      <Button
        type="button"
        size="sm"
        variant={picked === scfID ? "default" : "outline"}
        disabled={choose.isPending}
        onClick={(e) => {
          choose.reset();
          pickedFrom.current = e.currentTarget;
          setPicked(scfID);
          setPicks((n) => n + 1);
        }}
        data-testid="unmapped-pick"
      >
        Pick {scfID}
      </Button>
    ) : null;

  return (
    <div className="space-y-4" data-testid="unmapped-choices">
      {control.anchor_fit === "none" ? (
        <p className="text-sm" data-testid="unmapped-existing-note">
          Recorded as having no SCF fit
          {control.anchor_fit_note ? `: ${control.anchor_fit_note}` : "."}
        </p>
      ) : null}
      <div className="space-y-2">
        <h3 className="text-sm font-medium">
          Suggested anchors{release ? ` · SCF ${release}` : ""}
        </h3>
        {candidates.length === 0 ? (
          <p className="text-sm text-muted-foreground">No suggestions.</p>
        ) : (
          <ul className="space-y-2">
            {candidates.map((c) => (
              <li
                key={c.scf_anchor_id}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2"
                data-testid="unmapped-candidate"
                data-scf-id={c.scf_id}
              >
                <div className="space-y-0.5">
                  <p className="text-sm">
                    <span className="font-mono">{c.scf_id}</span> {c.title}
                  </p>
                  <p className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                    <Badge variant="secondary">{sourceLabel(c)}</Badge>
                    <span data-testid="unmapped-candidate-fit">
                      {fitLabel(c)}
                    </span>
                  </p>
                </div>
                {pickButton(c.scf_id)}
              </li>
            ))}
          </ul>
        )}
      </div>

      {release ? (
        <form
          className="space-y-2"
          onSubmit={(e) => {
            e.preventDefault();
            setSubmitted(query.trim());
          }}
        >
          <label
            className="block text-sm font-medium"
            htmlFor={`${fieldID}-search`}
          >
            Search the catalog
          </label>
          <div className="flex gap-2">
            <Input
              id={`${fieldID}-search`}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="SCF code or title"
              maxLength={64}
              data-testid="unmapped-search"
            />
            <Button
              type="submit"
              variant="outline"
              size="sm"
              disabled={query.trim().length < 2}
            >
              Search
            </Button>
          </div>
          {searchQ.isError ? (
            <p className="text-sm text-destructive">
              {(searchQ.error as Error).message}
            </p>
          ) : null}
          {searchQ.data?.truncated ? (
            <p
              className="text-sm text-muted-foreground"
              data-testid="unmapped-search-truncated"
            >
              Showing the first {searchQ.data.anchors.length} matches. Narrow
              the search to see the rest.
            </p>
          ) : null}
          {searchQ.data ? (
            searchQ.data.anchors.length === 0 ? (
              <p className="text-sm text-muted-foreground">
                No matching anchors.
              </p>
            ) : (
              <ul className="max-h-64 space-y-1 overflow-y-auto">
                {searchQ.data.anchors.map((a) => (
                  <li
                    key={a.id}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-1.5 text-sm"
                    data-testid="unmapped-search-result"
                  >
                    <span>
                      <span className="font-mono">{a.scf_id}</span> {a.name}
                    </span>
                    {pickButton(a.scf_id)}
                  </li>
                ))}
              </ul>
            )
          ) : null}
        </form>
      ) : null}

      {canWrite && picked ? (
        <AnchorFitQuestion
          key={picked}
          scfID={picked}
          focusKey={picks}
          busy={choose.isPending}
          onCancel={() => {
            setPicked("");
            pickedFrom.current?.focus();
          }}
          onConfirm={(answer) => choose.mutate({ scfID: picked, answer })}
        >
          {control.anchor_fit === "none" && control.anchor_fit_note ? (
            <p className="text-sm" data-testid="unmapped-question-note">
              Recorded as having no SCF fit: {control.anchor_fit_note}
            </p>
          ) : null}
          <p className="text-sm" data-testid="unmapped-stays-behind">
            This writes a new version. Owner, risk, exception and other links
            stay on the old version until a tenant admin carries them forward.
            Its evidence and state stay there; the new version needs new
            evidence.
          </p>
        </AnchorFitQuestion>
      ) : null}

      {canWrite && control.anchor_fit === "not_mapped_yet" ? (
        <form
          className="space-y-2 rounded-md border border-dashed p-3"
          onSubmit={(e) => {
            e.preventDefault();
            if (note.trim()) choose.mutate({ note: note.trim() });
          }}
        >
          <label
            className="block text-sm font-medium"
            htmlFor={`${fieldID}-note`}
          >
            No SCF control fits
          </label>
          <textarea
            id={`${fieldID}-note`}
            className="min-h-16 w-full rounded-md border bg-background p-2 text-sm"
            placeholder="Why no SCF control fits (required)"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            maxLength={2000}
            data-testid="unmapped-note"
          />
          <Button
            type="submit"
            variant="outline"
            size="sm"
            disabled={!note.trim() || choose.isPending}
            data-testid="unmapped-no-fit"
          >
            Confirm nothing fits
          </Button>
        </form>
      ) : null}

      {choose.isError ? (
        <Alert variant="destructive" data-testid="unmapped-choose-error">
          <AlertDescription>{(choose.error as Error).message}</AlertDescription>
        </Alert>
      ) : null}
    </div>
  );
}

// SettledNotice is what a settled control leaves behind: the choice and,
// for a mapping, the framework requirements its new version now reaches.
function SettledNotice({ settled }: { settled: Settled }) {
  const { control, result } = settled;
  const mapped = Boolean(result.scf_id);
  const coverageQ = useQuery({
    queryKey: ["control", result.control_id, "coverage"],
    queryFn: () => fetchControlCoverage(result.control_id),
    enabled: mapped,
  });
  const requirements = coverageQ.data?.requirements ?? [];
  return (
    <Alert data-testid="unmapped-settled">
      <AlertTitle>
        {control.org_control_id}{" "}
        {mapped
          ? `mapped to ${result.scf_id} (SCF ${result.scf_release})`
          : "confirmed: no SCF control fits"}
      </AlertTitle>
      <AlertDescription className="space-y-1">
        {mapped ? (
          <p data-testid="unmapped-coverage">
            {coverageQ.isLoading
              ? "Reading framework coverage…"
              : coverageQ.isError
                ? "Could not read framework coverage."
                : requirements.length === 0
                  ? "This anchor reaches no framework requirement."
                  : `Now maps to ${requirements
                      .map(
                        (r) =>
                          `${r.framework_name} ${r.code}${
                            r.exclusion ? " (excluded by SoA)" : ""
                          }`,
                      )
                      .join(", ")}.`}
          </p>
        ) : null}
        <p>
          <Link
            href={`/controls/${encodeURIComponent(result.control_id)}`}
            className="underline underline-offset-3"
          >
            {control.title} (version {result.version})
          </Link>
        </p>
        <LeftBehindNotice links={result.links_left_behind} />
      </AlertDescription>
    </Alert>
  );
}
