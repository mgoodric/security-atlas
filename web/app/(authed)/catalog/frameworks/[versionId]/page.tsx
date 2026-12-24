"use client";

// #3219 — one framework version's requirements. A requirement no mapping
// ties to an SCF control reads "Not mapped". #3220: the list can show only
// the unmapped ones, flags org mappings an SCF release change left behind,
// and takes a file of the organisation's mappings (bundled frameworks too,
// #3329).

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useParams } from "next/navigation";
import { useState } from "react";

import { CarryOver } from "@/components/mappings/carry-over";
import { MappingImport } from "@/components/mappings/mapping-import";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { buttonVariants } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { getVersionRequirements } from "@/lib/api/framework-import";
import { getMe } from "@/lib/api/me";

const byCode = new Intl.Collator(undefined, { numeric: true });

export default function FrameworkVersionPage() {
  const { versionId } = useParams<{ versionId: string }>();
  const [filter, setFilter] = useState("");
  const [unmappedOnly, setUnmappedOnly] = useState(false);
  const q = useQuery({
    queryKey: ["framework-version", versionId, "requirements"],
    queryFn: () => getVersionRequirements(versionId),
  });

  const needle = filter.trim().toLowerCase();
  const all = q.data?.requirements ?? [];
  const shown = all
    .filter((r) => !unmappedOnly || !r.mapped)
    .filter((r) => `${r.code} ${r.title}`.toLowerCase().includes(needle))
    .sort((a, b) => byCode.compare(a.code, b.code));
  const mapped = all.filter((r) => r.mapped).length;
  // Mappings carry over between versions of your own framework only (#3349).
  const own = Boolean(q.data?.framework.organisation_owned);
  // Set by the organisation's own mappings only, on any framework (#3329).
  const stale = all.filter((r) => r.needs_remap).length;
  const meQ = useQuery({ queryKey: ["me"], queryFn: getMe });

  return (
    <PageShell
      title={
        q.data
          ? `${q.data.framework.name} ${q.data.version.version}`
          : "Framework"
      }
      subtitle={
        q.data
          ? `${mapped} of ${all.length} requirements mapped, ${
              all.length - mapped
            } not mapped.`
          : null
      }
      actions={
        <Link
          href="/catalog/frameworks"
          className={buttonVariants({ variant: "outline", size: "sm" })}
        >
          All frameworks
        </Link>
      }
      data-testid="framework-version-page"
    >
      {q.isLoading ? <Skeleton className="h-32 w-full" /> : null}
      {q.error ? (
        <Alert variant="destructive">
          <AlertDescription>{q.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {q.data ? (
        <div className="space-y-4">
          {stale > 0 ? (
            <Alert data-testid="framework-needs-remap">
              <AlertDescription>
                {stale === 1
                  ? "1 requirement has a mapping"
                  : `${stale} requirements have mappings`}{" "}
                that could not be carried over to SCF {q.data.scf_release}. Open
                each one marked Needs remapping.
              </AlertDescription>
            </Alert>
          ) : null}
          {own && q.data.version.status === "current" ? (
            <CarryOver versionId={versionId} release={q.data.scf_release} />
          ) : null}
          <div className="flex flex-wrap items-center gap-4">
            <Input
              type="search"
              aria-label="Filter requirements"
              placeholder="Filter by code or title"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              className="max-w-sm"
            />
            <label className="flex items-center gap-2 text-sm">
              <Checkbox
                checked={unmappedOnly}
                onCheckedChange={(v) => setUnmappedOnly(v === true)}
              />
              Show only unmapped
            </label>
          </div>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Code</TableHead>
                <TableHead>Requirement</TableHead>
                <TableHead>Mapping</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {shown.map((r) => (
                <TableRow key={r.id} data-testid="framework-requirement">
                  <TableCell className="align-top font-mono text-xs">
                    <Link href={`/requirements/${r.id}`} className="underline">
                      {r.code}
                    </Link>
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <div className="font-medium">{r.title}</div>
                    {r.body ? (
                      <div className="text-muted-foreground">{r.body}</div>
                    ) : null}
                  </TableCell>
                  <TableCell className="align-top">
                    <Badge variant={r.mapped ? "secondary" : "outline"}>
                      {r.mapped ? "Mapped" : "Not mapped"}
                    </Badge>
                    {r.needs_remap ? (
                      <Badge variant="warning" className="ml-1">
                        Needs remapping
                      </Badge>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {meQ.data?.is_approver ? (
            <MappingImport
              framework={q.data.framework.slug}
              version={q.data.version.version}
              versionId={versionId}
              release={q.data.scf_release}
            />
          ) : null}
        </div>
      ) : null}
    </PageShell>
  );
}
