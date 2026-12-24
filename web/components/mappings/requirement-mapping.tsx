"use client";

// #3220 — map one of the organisation's own requirements to SCF anchors, and
// retire a mapping (#3329: retiring also on bundled frameworks). The platform keeps the role guard (admin or
// grc_engineer) and the validation; a refusal is shown inline.

import {
  useIsMutating,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import Link from "next/link";
import { useEffect, useId, useRef, useState } from "react";

import { strmStyle } from "@/components/control/strm";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import {
  useFocusAfterRemoval,
  useTriggerRefs,
} from "@/components/ui/row-actions";
import { addOverlayEdge, OVERLAY_RELATIONSHIPS } from "@/lib/api/audited-under";
import { APIError } from "@/lib/api/base";
import {
  fetchRequirementMappings,
  RELATIONSHIP_HELP,
  retireMapping,
  splitMappings,
  type OverlayEdge,
} from "@/lib/api/framework-mapping";
import { getMe } from "@/lib/api/me";
import { searchAnchors, type SCFAnchor } from "@/lib/api/remap";
import type { RequirementCoverage } from "@/lib/api/requirement-coverage";

const SELECT_CLASS =
  "h-8 rounded-md border bg-background px-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";

export function RequirementMapping({
  detail,
  retireOnly = false,
}: {
  detail: RequirementCoverage;
  /** A bundled framework: list and retire only, and nothing when empty. */
  retireOnly?: boolean;
}) {
  const { framework, requirement, scf_release: release } = detail;
  const qc = useQueryClient();
  const key = ["requirement-mappings", requirement.id];
  const q = useQuery({
    queryKey: key,
    queryFn: () => fetchRequirementMappings(framework.slug, requirement.code),
  });
  // The platform admits admin and grc_engineer to these writes.
  const meQ = useQuery({ queryKey: ["me"], queryFn: getMe });
  const canEdit = Boolean(meQ.data?.is_approver);
  const listOnly = retireOnly || !canEdit;
  const refresh = () =>
    Promise.all([
      qc.invalidateQueries({ queryKey: key }),
      qc.invalidateQueries({ queryKey: ["requirement", requirement.id] }),
      qc.invalidateQueries({
        queryKey: ["framework-version", framework.version_id],
      }),
    ]);
  // The list filter has no version, so keep this version's requirement only.
  const mine = (q.data?.overlay_edges ?? []).filter(
    (e) => e.framework_requirement_id === requirement.id,
  );
  const { current, stale, twins } = splitMappings(mine, release);

  // A retired row takes focus with it (#3374). The card's title is the last
  // resort, so the card stays once a retire has been asked for, even when a
  // bundled framework has no mapping left.
  const titleRef = useRef<HTMLDivElement>(null);
  const triggers = useTriggerRefs();
  const [retireAsked, setRetireAsked] = useState(false);
  // A retire can fail and still lose its row (someone else got there first),
  // so the card says why once the row has gone.
  const [failed, setFailed] = useState<{ edge: OverlayEdge; why: string }>();
  const retiring = useIsMutating({
    mutationKey: ["retire-mapping", requirement.id],
  });
  const removal = useFocusAfterRemoval(
    [...current, ...stale].map((e) => e.id),
    {
      get: triggers.get,
      fallback: () => titleRef.current,
      settled: retiring === 0,
    },
  );

  // Nothing of yours to retire, or a role that may not read the mappings.
  const refused = q.error instanceof APIError && q.error.status === 403;
  if (retireOnly && !retireAsked && mine.length === 0 && (!q.error || refused))
    return null;

  return (
    <Card data-testid="requirement-mapping">
      <CardHeader>
        <CardTitle ref={titleRef} tabIndex={-1}>
          {listOnly ? "Your mappings" : "Map to SCF"}
        </CardTitle>
        <CardDescription>
          Your mappings from this requirement to SCF anchors. Your controls on
          an anchor then count toward this requirement.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {q.error ? (
          <Alert variant="destructive">
            <AlertDescription>{q.error.message}</AlertDescription>
          </Alert>
        ) : null}
        {q.isLoading ? (
          <p role="status" className="text-sm text-muted-foreground">
            Loading your mappings…
          </p>
        ) : null}
        {stale.length > 0 ? (
          <Alert data-testid="mapping-needs-remap">
            <AlertDescription>
              These mappings were not carried over to SCF {release}, so they no
              longer count.{" "}
              {!canEdit ? null : retireOnly ? (
                <>
                  Approve their successors on the{" "}
                  <Link href="/controls/remap" className="underline">
                    remap page
                  </Link>
                  , or retire them.
                </>
              ) : (
                "Map the requirement again, then retire the old mapping."
              )}
            </AlertDescription>
          </Alert>
        ) : null}
        {failed && !mine.some((e) => e.id === failed.edge.id) ? (
          <p role="alert" className="text-destructive">
            {failed.edge.anchor_code}: {failed.why}
          </p>
        ) : null}
        <ul className="space-y-2">
          {[...current, ...stale].map((e) => (
            <MappingRow
              key={e.id}
              edge={e}
              stale={stale.includes(e)}
              also={twins(e).filter((t) => t.id !== e.id)}
              onSettled={refresh}
              onRetire={() => {
                setRetireAsked(true);
                setFailed(undefined);
                removal.arm(e.id);
              }}
              onFailed={(why) => setFailed({ edge: e, why })}
              triggerRef={triggers.ref(e.id)}
              canRetire={canEdit}
            />
          ))}
        </ul>
        {listOnly ? null : release ? (
          <AddMapping detail={detail} release={release} onAdded={refresh} />
        ) : (
          <p className="text-sm text-muted-foreground">
            No SCF release is loaded, so there is nothing to map to yet.
          </p>
        )}
      </CardContent>
    </Card>
  );
}

function MappingRow({
  edge,
  stale,
  also,
  onSettled,
  onRetire,
  onFailed,
  triggerRef,
  canRetire,
}: {
  canRetire: boolean;
  edge: OverlayEdge;
  stale: boolean;
  also: OverlayEdge[];
  onSettled: () => Promise<unknown>;
  onRetire: () => void;
  onFailed: (why: string) => void;
  triggerRef: (el: HTMLElement | null) => void;
}) {
  const [open, setOpen] = useState(false);
  const [reason, setReason] = useState("");
  // "Retire" and "Cancel" each remove the focused control, so move focus.
  const retireRef = useRef<HTMLButtonElement>(null);
  const reasonRef = useRef<HTMLInputElement>(null);
  const moveFocus = useRef(false);
  const toggle = (next: boolean) => {
    moveFocus.current = true;
    setOpen(next);
  };
  useEffect(() => {
    if (!moveFocus.current) return;
    moveFocus.current = false;
    (open ? reasonRef : retireRef).current?.focus();
  }, [open]);
  const retire = useMutation({
    mutationKey: ["retire-mapping", edge.framework_requirement_id],
    mutationFn: async () => {
      // The older-release originals of a carried mapping go with it, or the
      // requirement would ask for it to be mapped again.
      for (const e of [...(stale ? [] : also), edge]) {
        await retireMapping(e.id, reason.trim());
      }
    },
    onError: (err) => onFailed(err.message),
    onSettled,
  });
  return (
    <li className="text-sm" data-testid="requirement-mapping-row">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono text-xs">
          {edge.anchor_code}
          {stale ? `@${edge.scf_release}` : null}
        </span>
        <span>
          {strmStyle(edge.relationship_type).label}, {edge.strength}
        </span>
        <span className="text-muted-foreground">{edge.rationale}</span>
        {!open && canRetire ? (
          <Button
            ref={(el) => {
              retireRef.current = el;
              triggerRef(el);
            }}
            type="button"
            variant="outline"
            size="sm"
            onClick={() => toggle(true)}
          >
            Retire
          </Button>
        ) : null}
      </div>
      {open ? (
        <form
          className="mt-2 flex flex-wrap items-center gap-2"
          onSubmit={(ev) => {
            ev.preventDefault();
            if (retire.isPending || !reason.trim()) return;
            onRetire();
            retire.mutate();
          }}
        >
          <Input
            ref={reasonRef}
            aria-label="Reason for retiring"
            placeholder="Why retire this mapping?"
            value={reason}
            onChange={(ev) => setReason(ev.target.value)}
            className="max-w-sm"
            required
          />
          <Button
            type="submit"
            size="sm"
            disabled={!reason.trim() || retire.isPending}
            // Stays focusable while retiring, so keyboard focus isn't lost.
            focusableWhenDisabled
            className="aria-disabled:opacity-50"
          >
            {retire.isPending ? "Retiring…" : "Retire mapping"}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => toggle(false)}
          >
            Cancel
          </Button>
        </form>
      ) : null}
      {retire.error ? (
        <p role="alert" className="text-destructive">
          {retire.error.message}
        </p>
      ) : null}
    </li>
  );
}

function AddMapping({
  detail,
  release,
  onAdded,
}: {
  detail: RequirementCoverage;
  release: string;
  onAdded: () => Promise<unknown>;
}) {
  const id = useId();
  const { framework, requirement } = detail;
  const [search, setSearch] = useState("");
  const [anchor, setAnchor] = useState<SCFAnchor | null>(null);
  const [relationship, setRelationship] = useState<string>("");
  const [strength, setStrength] = useState("");
  const [rationale, setRationale] = useState("");
  const [sourceRef, setSourceRef] = useState("Mapped in security-atlas");

  // Choosing an anchor and "Change" each remove the focused control, so move
  // focus to what replaces it.
  const searchRef = useRef<HTMLInputElement>(null);
  const changeRef = useRef<HTMLButtonElement>(null);
  const moveFocus = useRef(false);
  const choose = (next: SCFAnchor | null) => {
    moveFocus.current = true;
    setAnchor(next);
  };
  useEffect(() => {
    if (!moveFocus.current) return;
    moveFocus.current = false;
    (anchor ? changeRef : searchRef).current?.focus();
  }, [anchor]);

  const needle = search.trim();
  const results = useQuery({
    queryKey: ["scf-anchor-search", release, needle],
    queryFn: () => searchAnchors(release, needle),
    enabled: needle.length >= 2 && !anchor,
  });

  const value = Number(strength);
  const ready =
    Boolean(anchor && relationship && rationale.trim() && sourceRef.trim()) &&
    strength.trim() !== "" &&
    value >= 0 &&
    value <= 1;

  const add = useMutation({
    mutationFn: () =>
      addOverlayEdge({
        framework: framework.slug,
        framework_version: framework.version,
        requirement_code: requirement.code,
        scf_release: release,
        anchor_code: anchor!.scf_id,
        relationship_type: relationship,
        strength: value,
        rationale: rationale.trim(),
        source_ref: sourceRef.trim(),
      }),
    onSuccess: async () => {
      setAnchor(null);
      setSearch("");
      setRelationship("");
      setStrength("");
      setRationale("");
      await onAdded();
    },
  });

  return (
    <form
      className="space-y-3 border-t pt-3"
      data-testid="add-mapping-form"
      onSubmit={(ev) => {
        ev.preventDefault();
        add.mutate();
      }}
    >
      <div className="space-y-1">
        <label htmlFor={`${id}-anchor`} className="text-sm font-medium">
          SCF anchor
        </label>
        {anchor ? (
          <div className="flex items-center gap-2 text-sm">
            <span className="font-mono text-xs">{anchor.scf_id}</span>
            <span>{anchor.name}</span>
            <Button
              ref={changeRef}
              type="button"
              variant="outline"
              size="sm"
              onClick={() => choose(null)}
            >
              Change
            </Button>
          </div>
        ) : (
          <Input
            ref={searchRef}
            id={`${id}-anchor`}
            type="search"
            placeholder="Search SCF by code or title"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            className="max-w-sm"
          />
        )}
        {!anchor && results.isFetching ? (
          <p role="status" className="text-sm text-muted-foreground">
            Searching…
          </p>
        ) : null}
        {!anchor && results.data ? (
          <ul className="space-y-1" data-testid="anchor-results">
            {results.data.anchors.map((a) => (
              <li key={a.id}>
                <button
                  type="button"
                  className="text-left text-sm underline-offset-3 hover:underline"
                  onClick={() => choose(a)}
                >
                  <span className="font-mono text-xs">{a.scf_id}</span> {a.name}
                </button>
              </li>
            ))}
            {results.data.anchors.length === 0 ? (
              <li className="text-sm text-muted-foreground">No match.</li>
            ) : null}
            {results.data.truncated ? (
              <li className="text-xs text-muted-foreground">
                More match. Type more to narrow the list.
              </li>
            ) : null}
          </ul>
        ) : null}
        {results.error ? (
          <p role="alert" className="text-sm text-destructive">
            {results.error.message}
          </p>
        ) : null}
      </div>

      <div className="flex flex-wrap gap-4">
        <label className="flex flex-col gap-1 text-sm font-medium">
          Relationship
          <select
            className={SELECT_CLASS}
            value={relationship}
            onChange={(e) => setRelationship(e.target.value)}
          >
            <option value="">Choose…</option>
            {OVERLAY_RELATIONSHIPS.map((r) => (
              <option key={r} value={r}>
                {strmStyle(r).label}
              </option>
            ))}
          </select>
        </label>
        <label className="flex flex-col gap-1 text-sm font-medium">
          Strength (0 to 1)
          <Input
            type="number"
            min={0}
            max={1}
            step="any"
            value={strength}
            onChange={(e) => setStrength(e.target.value)}
            className="w-28"
          />
        </label>
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-2 text-xs text-muted-foreground">
        {OVERLAY_RELATIONSHIPS.map((r) => (
          <div key={r} className="contents">
            <dt className="font-medium">{strmStyle(r).label}</dt>
            <dd>{RELATIONSHIP_HELP[r]}</dd>
          </div>
        ))}
      </dl>
      <label className="flex flex-col gap-1 text-sm font-medium">
        Rationale
        <textarea
          className="min-h-20 rounded-md border bg-background px-2 py-1 text-sm font-normal"
          value={rationale}
          maxLength={4000}
          onChange={(e) => setRationale(e.target.value)}
        />
      </label>
      <label className="flex flex-col gap-1 text-sm font-medium">
        Source
        <Input
          value={sourceRef}
          maxLength={1000}
          onChange={(e) => setSourceRef(e.target.value)}
          className="max-w-sm"
        />
      </label>
      {add.error ? (
        <p role="alert" className="text-sm text-destructive">
          {add.error.message}
        </p>
      ) : null}
      <Button type="submit" size="sm" disabled={!ready || add.isPending}>
        Add mapping
      </Button>
    </form>
  );
}
