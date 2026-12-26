"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { use } from "react";

import { BoardNarrative } from "@/components/board-pack/board-narrative";
import { CoverageTrend } from "@/components/board-pack/coverage-trend";
import { ExportBar } from "@/components/board-pack/export-bar";
import {
  FindingRow,
  FindingsList,
} from "@/components/board-pack/findings-list";
import { InvestmentPanel } from "@/components/board-pack/investment-panel";
import { OperationalTiles } from "@/components/board-pack/operational-tiles";
import { PackHeader } from "@/components/board-pack/pack-header";
import {
  FrameworkPostureRow,
  PostureTiles,
} from "@/components/board-pack/posture-tiles";
import { PublishFooter } from "@/components/board-pack/publish-footer";
import { SectionCard } from "@/components/board-pack/section-card";
import {
  RiskAgingRow,
  TopRisksTable,
} from "@/components/board-pack/top-risks-table";
import { VendorBurndownPanel } from "@/components/board-pack/vendor-burndown-panel";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Skeleton } from "@/components/ui/skeleton";
import { APIError } from "@/lib/api/base";
import {
  BoardPack,
  BoardPackSection,
  getBoardPack,
  packSectionKeys,
  sectionLabel,
} from "@/lib/api/board";
import { getMe } from "@/lib/api/me";

// Slice 043 — quarterly board pack preview/export view.
//
// The detail page walks the FIXED section keys in canonical order and
// composes a polished, mockup-faithful view (Plans/_archive/mockups/board-pack.html).
// For a DRAFT pack each section is editable + per-section approvable
// (role-gated on /v1/me is_tenant_admin, #3329). Publish is
// enabled only once every section is approved (slice 032 decision D6).
// A PUBLISHED pack renders read-only — every edit / approve / publish
// control is hidden (AC-7).
//
// The section-specific structured visuals (posture tiles, top-risks
// table, coverage trend, findings list, operational tiles, investment
// panel, asks list) are individual presentational components in
// `web/components/board-pack/`. The wire shapes mirror slice 032's
// pack.go Section.Data.

export default function BoardPackDetailPage({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = use(params);
  const queryClient = useQueryClient();

  const packQuery = useQuery({
    queryKey: ["board-pack", id],
    queryFn: () => getBoardPack(id),
  });

  // Approver gate (AC-3). The platform always enforces its own publish
  // gate; this UI gate is defense-in-depth + a clearer affordance.
  const meQuery = useQuery({
    queryKey: ["me"],
    queryFn: getMe,
    staleTime: 60_000,
  });
  // The API admits a tenant admin, not only a super-admin, and a web sign-in
  // is the only way to approve (#3329).
  const canApprove = meQuery.data?.is_tenant_admin === true;

  if (packQuery.isLoading) {
    return (
      <PageShell title="Board pack" bodyClassName="space-y-4">
        <Skeleton className="h-10 w-72" />
        <Skeleton className="h-40 w-full" />
        <Skeleton className="h-40 w-full" />
      </PageShell>
    );
  }
  if (packQuery.isError || !packQuery.data) {
    return (
      <PageShell title="Board pack" bodyClassName="">
        <Alert variant="destructive">
          <AlertTitle>Could not load the board pack</AlertTitle>
          <AlertDescription>
            {packQuery.error instanceof APIError
              ? packQuery.error.message
              : "Unexpected error."}
          </AlertDescription>
        </Alert>
        <Link
          href="/board-packs"
          className="mt-4 inline-block text-sm underline"
        >
          Back to board packs
        </Link>
      </PageShell>
    );
  }

  const pack = packQuery.data;
  const isPublished = pack.status === "published";
  const { allApproved, unapprovedTitles } = approvalState(pack);
  // Sections of a module switched off at generation are not part of the
  // pack (#2175).
  const sectionKeys = packSectionKeys(pack.content);
  const narrative = pack.content.narrative ?? [];
  const staleKeys = pack.stale_narrative ?? [];
  const staleTitles = narrative
    .filter((n) => staleKeys.includes(n.key))
    .map((n) => n.title);

  const onMutated = (updated: BoardPack) =>
    queryClient.setQueryData(["board-pack", id], updated);

  // Approved sections count — used in the header progress badge.
  const approvedCount = sectionKeys.filter(
    (k) => pack.content.sections[k]?.approved,
  ).length;

  return (
    <div
      // `paper`: the sheet always renders light, whatever the app theme
      // (#2057). Everything inside uses theme tokens, which `.paper` pins
      // to the light set in globals.css.
      className="paper bg-muted print:bg-background"
      data-testid="board-pack-view"
    >
      <ExportBar
        packID={id}
        periodEnd={pack.period_end}
        status={pack.status}
        canApprove={canApprove}
      />
      <main className="mx-auto max-w-5xl px-4 py-10 md:px-8">
        <PackHeader
          periodEnd={pack.period_end}
          status={pack.status}
          generatedAt={pack.content.generated_at}
          publishedBy={pack.published_by}
          approvedCount={approvedCount}
          totalSections={sectionKeys.length}
        />

        {staleTitles.length > 0 && (
          <Alert className="mb-6 print:hidden" data-testid="narrative-stale">
            <AlertTitle>Board narrative out of date</AlertTitle>
            <AlertDescription>
              The approved text has changed since this pack was generated:{" "}
              {staleTitles.join(", ")}. This draft cannot be published. Generate
              a new pack; edits made to the sections of this draft are not
              carried over.
            </AlertDescription>
          </Alert>
        )}

        {sectionKeys.map((key, i) => {
          const section = pack.content.sections[key];
          // AC-3: never silently drop a slot. A missing section (an
          // incomplete stored pack) renders a clear "not generated" state
          // under its human label rather than a blank gap in the numbering.
          if (!section) {
            return <MissingSection key={key} index={i + 1} sectionKey={key} />;
          }
          return (
            <SectionCard
              key={key}
              index={i + 1}
              packID={id}
              // A section served with an empty title still gets a human
              // label (AC-2) — resolve it before handing to the card.
              section={{ ...section, title: sectionLabel(key, section) }}
              isPublished={isPublished}
              canApprove={canApprove}
              contentHash={pack.section_hashes?.[key] ?? ""}
              onStale={() => void packQuery.refetch()}
              onMutated={onMutated}
            >
              <SectionStructured section={section} />
            </SectionCard>
          );
        })}

        {narrative.length > 0 && (
          <BoardNarrative
            sections={narrative}
            staleKeys={staleKeys}
            periodEnd={pack.period_end}
          />
        )}

        <div className="mt-8">
          <PublishFooter
            packID={id}
            isPublished={isPublished}
            allApproved={allApproved}
            canApprove={canApprove}
            publishedBy={pack.published_by}
            publishedAt={pack.published_at}
            unapprovedTitles={unapprovedTitles}
            blockedReason={
              staleTitles.length > 0
                ? `Out of date: ${staleTitles.join(", ")}. Generate a new pack.`
                : undefined
            }
            onPublished={onMutated}
            onRefused={() => void packQuery.refetch()}
          />
        </div>

        <footer className="mt-10 space-y-1 text-xs text-muted-foreground">
          <div>
            Generated by security-atlas board-report engine · all metrics
            sourced from the evidence ledger and risk register.
          </div>
          <div>
            Section narratives are templated. A board narrative, where present,
            is AI-assisted text a person approved. Publication freezes the pack
            as an immutable artifact.
          </div>
        </footer>
      </main>
    </div>
  );
}

// SectionStructured chooses the structured visual for one section based
// on its key. Wire shapes mirror slice 032 pack.go SectionData.
function SectionStructured({ section }: { section: BoardPackSection }) {
  const data = section.data ?? {};
  switch (section.key) {
    case "posture":
      return (
        <PostureTiles
          frameworks={(data.frameworks as FrameworkPostureRow[]) ?? []}
        />
      );
    case "top_risks":
      return <TopRisksTable risks={(data.top_risks as RiskAgingRow[]) ?? []} />;
    case "coverage_trend":
      return (
        <CoverageTrend
          baseline={data.baseline_coverage_pct ?? 0}
          current={data.coverage_pct ?? 0}
          noBaseline={data.no_baseline ?? false}
          delta={data.coverage_delta ?? 0}
        />
      );
    case "open_findings":
      return (
        <FindingsList
          findings={(data.findings as FindingRow[]) ?? []}
          count={data.findings_count ?? 0}
        />
      );
    case "vendor_burndown":
      return (
        <VendorBurndownPanel
          total={data.vendor_burndown_total}
          onTime={data.vendor_burndown_on_time}
          pastDue={data.vendor_burndown_past_due}
          onTimePct={data.vendor_burndown_on_time_pct}
        />
      );
    case "operational_metrics":
      return (
        <OperationalTiles
          phishingPassRatePct={data.phishing_pass_rate_pct}
          p1PatchMedianDays={data.p1_patch_median_days}
          incidentCount={data.incident_count}
          vendorReviewsOnTime={data.vendor_reviews_on_time}
          vendorReviewsTotal={data.vendor_reviews_total}
        />
      );
    case "investment":
      return (
        <InvestmentPanel
          spendUSD={data.spend_usd ?? 0}
          coverageDelta={data.coverage_delta ?? 0}
          costPerCoveragePoint={data.cost_per_coverage_point ?? 0}
          notAvailable={data.no_baseline ?? false}
        />
      );
    case "asks":
      return null; // freeform — the narrative textarea IS the section
    default:
      return null;
  }
}

// MissingSection renders the AC-3 graceful state for a fixed section key
// that the stored pack does not carry: the §NN header + the human label +
// a muted "not generated" note. It keeps the section numbering contiguous
// (no §04 -> §06 jump) and never surfaces the raw key.
function MissingSection({
  index,
  sectionKey,
}: {
  index: number;
  sectionKey: string;
}) {
  return (
    <section
      className="mb-6 rounded-2xl border border-dashed border-border bg-card p-7"
      data-testid={`section-missing-${sectionKey}`}
    >
      <header className="mb-3 flex items-baseline gap-2">
        <span className="font-mono text-xs text-muted-foreground">
          § {String(index).padStart(2, "0")}
        </span>
        <h2 className="text-xl font-semibold tracking-tight">
          {sectionLabel(sectionKey)}
        </h2>
      </header>
      <p className="text-sm italic text-muted-foreground">
        This section was not generated for this pack. Regenerate the pack to
        populate it before publishing.
      </p>
    </section>
  );
}

// approvalState computes whether every fixed section is approved (the
// publish gate) and the human-readable titles of the unapproved ones
// (for the "not ready to publish" alert). A section that is missing or
// carries an empty title still surfaces a human label, never the raw key
// (AC-2 + AC-3) — and a missing section counts as unapproved (the page
// cannot publish a pack with an ungenerated section).
function approvalState(pack: BoardPack): {
  allApproved: boolean;
  unapprovedTitles: string[];
} {
  const unapproved: string[] = [];
  for (const key of packSectionKeys(pack.content)) {
    const section = pack.content.sections[key];
    if (!section || !section.approved) {
      unapproved.push(sectionLabel(key, section));
    }
  }
  return { allApproved: unapproved.length === 0, unapprovedTitles: unapproved };
}
