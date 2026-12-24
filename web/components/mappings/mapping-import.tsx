"use client";

// #3220 — load many mappings from a CSV or YAML file, under the overlay
// import's rules: all rows or none, every refused row named with its reason.

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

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
import { importMappings } from "@/lib/api/framework-mapping";

export function MappingImport({
  framework,
  version,
  versionId,
  release,
}: {
  framework: string;
  version: string;
  versionId: string;
  release: string | null;
}) {
  const qc = useQueryClient();
  const [file, setFile] = useState<File | null>(null);
  const load = useMutation({
    mutationFn: () => importMappings(file!),
    onSuccess: () =>
      qc.invalidateQueries({ queryKey: ["framework-version", versionId] }),
  });
  return (
    <Card data-testid="mapping-import">
      <CardHeader>
        <CardTitle>Load mappings from a file</CardTitle>
        <CardDescription>
          A CSV or YAML file with the columns framework, framework_version,
          requirement_code, scf_release, anchor_code, relationship_type,
          strength, rationale and source_ref. For this list, framework is{" "}
          <code>{framework}</code>, framework_version is <code>{version}</code>
          {release ? (
            <>
              {" "}
              and scf_release is <code>{release}</code>
            </>
          ) : null}
          . Nothing is loaded if any row is refused. A CSV export of your
          mappings loads as it is; its retired rows are skipped.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            load.mutate();
          }}
        >
          <Input
            type="file"
            aria-label="Mappings file"
            accept=".csv,.yaml,.yml"
            onChange={(e) => {
              setFile(e.target.files?.[0] ?? null);
              load.reset();
            }}
            className="max-w-sm"
          />
          <Button type="submit" size="sm" disabled={!file || load.isPending}>
            Load mappings
          </Button>
        </form>
        {load.error ? (
          <Alert variant="destructive">
            <AlertDescription>{load.error.message}</AlertDescription>
          </Alert>
        ) : null}
        {/* Present before the result, so that it is announced. */}
        <div role="status">
          {load.data ? (
            <div data-testid="mapping-import-result" className="text-sm">
              {load.data.skipped?.length ? (
                <p>
                  {load.data.skipped.length} rows skipped: already held or
                  retired.
                </p>
              ) : null}
              <p>
                {load.data.written
                  ? `${load.data.created.length} mappings loaded.`
                  : `Nothing loaded: ${load.data.rejected.length} rows refused.`}
              </p>
              <ul>
                {load.data.rejected.map((r) => (
                  <li key={r.row}>
                    Row {r.row} (line {r.line}): {r.reason}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
        </div>
      </CardContent>
    </Card>
  );
}
