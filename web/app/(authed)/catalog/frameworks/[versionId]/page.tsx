"use client";

// #3219 — one framework version's requirements. A requirement no mapping
// ties to an SCF control reads "Not mapped".

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useParams } from "next/navigation";
import { useState } from "react";

import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { buttonVariants } from "@/components/ui/button";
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

const byCode = new Intl.Collator(undefined, { numeric: true });

export default function FrameworkVersionPage() {
  const { versionId } = useParams<{ versionId: string }>();
  const [filter, setFilter] = useState("");
  const q = useQuery({
    queryKey: ["framework-version", versionId, "requirements"],
    queryFn: () => getVersionRequirements(versionId),
  });

  const needle = filter.trim().toLowerCase();
  const all = q.data?.requirements ?? [];
  const shown = all
    .filter((r) => `${r.code} ${r.title}`.toLowerCase().includes(needle))
    .sort((a, b) => byCode.compare(a.code, b.code));
  const unmapped = all.filter((r) => !r.mapped).length;

  return (
    <PageShell
      title={
        q.data
          ? `${q.data.framework.name} ${q.data.version.version}`
          : "Framework"
      }
      subtitle={
        q.data ? `${all.length} requirements, ${unmapped} not mapped.` : null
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
          <Input
            type="search"
            aria-label="Filter requirements"
            placeholder="Filter by code or title"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            className="max-w-sm"
          />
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
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
    </PageShell>
  );
}
