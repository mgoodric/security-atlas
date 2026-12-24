"use client";

// #3219 — the frameworks the organisation can browse: the bundled catalog
// and the organisation's own. SCF is the control catalog, not a list of
// requirements, so it has its own page.

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";

import {
  RemoveFramework,
  RenameFramework,
} from "@/components/frameworks/manage-framework";
import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { listFrameworksWithVersions } from "@/lib/api/framework-import";
import { getMe } from "@/lib/api/me";

export default function FrameworksPage() {
  const q = useQuery({
    queryKey: ["frameworks", "versions"],
    queryFn: listFrameworksWithVersions,
  });
  const meQ = useQuery({ queryKey: ["me"], queryFn: getMe });
  const frameworks = (q.data ?? []).filter((f) => f.slug !== "scf");

  return (
    <PageShell
      title="Frameworks"
      subtitle="Bundled frameworks and the ones your organisation added. Only your organisation sees its own."
      actions={
        meQ.data?.is_approver ? (
          <Link
            href="/catalog/frameworks/import"
            className={buttonVariants({ size: "sm" })}
          >
            Add framework
          </Link>
        ) : null
      }
      data-testid="frameworks-page"
    >
      {q.isLoading ? <Skeleton className="h-32 w-full" /> : null}
      {q.error ? (
        <Alert variant="destructive">
          <AlertDescription>{q.error.message}</AlertDescription>
        </Alert>
      ) : null}
      {q.data && frameworks.length === 0 ? (
        <p className="text-sm text-muted-foreground">No frameworks loaded.</p>
      ) : null}
      {frameworks.length > 0 ? (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Framework</TableHead>
              <TableHead>Issuer</TableHead>
              <TableHead>Versions</TableHead>
              {meQ.data?.is_approver ? (
                <TableHead>
                  <span className="sr-only">Manage</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {frameworks.map((f) => (
              <TableRow key={f.id} data-testid={`framework-${f.slug}`}>
                <TableCell className="font-medium">
                  {f.name}
                  {f.organisation_owned ? (
                    <Badge variant="outline" className="ml-2">
                      Your organisation
                    </Badge>
                  ) : null}
                </TableCell>
                <TableCell>{f.issuer}</TableCell>
                <TableCell>
                  <ul className="flex flex-wrap gap-3">
                    {(f.versions ?? []).map((v) => (
                      <li key={v.id}>
                        <Link
                          href={`/catalog/frameworks/${v.id}`}
                          className="underline"
                        >
                          {v.version}
                        </Link>
                        {v.status !== "current" ? (
                          <span className="text-muted-foreground">
                            {" "}
                            ({v.status})
                          </span>
                        ) : null}
                        {meQ.data?.is_approver &&
                        f.organisation_owned &&
                        (f.versions?.length ?? 0) > 1 ? (
                          <span className="ml-1">
                            <RemoveFramework
                              target={{ versionId: v.id }}
                              label={`${f.name} version ${v.version}`}
                            />
                          </span>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </TableCell>
                {meQ.data?.is_approver ? (
                  <TableCell>
                    {f.organisation_owned ? (
                      <div className="flex gap-2">
                        <RenameFramework frameworkId={f.id} name={f.name} />
                        <RemoveFramework
                          target={{ frameworkId: f.id }}
                          label={f.name}
                        />
                      </div>
                    ) : null}
                  </TableCell>
                ) : null}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
    </PageShell>
  );
}
