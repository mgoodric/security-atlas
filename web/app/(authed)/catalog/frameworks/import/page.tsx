"use client";

// #3219 — add the organisation's own framework from a CSV or XLSX.
//
// Preview reads the file and saves nothing: every row comes back accepted or
// rejected with the reason, and columns the platform did not recognise are
// matched by hand. Confirm re-sends the same file with the preview's hash,
// which covers the file, name, version and columns.

import { useMutation, useQueryClient } from "@tanstack/react-query";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useId, useState } from "react";

import { PageShell } from "@/components/shell/page-shell";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { useToast } from "@/components/ui/toast";
import {
  addFramework,
  type ImportField,
  type ImportPreview,
  type ImportUpload,
  previewFramework,
} from "@/lib/api/framework-import";

const FIELDS: { field: ImportField; label: string }[] = [
  { field: "code", label: "Code" },
  { field: "title", label: "Title" },
  { field: "description", label: "Description (optional)" },
];

export default function FrameworkImportPage() {
  const router = useRouter();
  const { toast } = useToast();
  const ids = useId();
  const queryClient = useQueryClient();
  const [file, setFile] = useState<File | null>(null);
  const [name, setName] = useState("");
  const [version, setVersion] = useState("");
  const [mapping, setMapping] = useState<ImportUpload["mapping"]>({});
  const [preview, setPreview] = useState<ImportPreview | null>(null);

  const upload = (m: ImportUpload["mapping"]): ImportUpload => ({
    file: file!,
    name,
    version,
    mapping: m,
  });

  const previewM = useMutation({
    mutationFn: (m: ImportUpload["mapping"]) => previewFramework(upload(m)),
    onSuccess: setPreview,
  });
  const addM = useMutation({
    mutationFn: () => addFramework(upload(mapping), preview!.preview_sha256),
    onSuccess: (added) => {
      void queryClient.invalidateQueries({ queryKey: ["frameworks"] });
      toast(`Framework added: ${added.requirements} requirements`);
      router.push(`/catalog/frameworks/${added.framework_version_id}`);
    },
  });

  // A change to any input makes the preview stale.
  const reset = () => {
    setPreview(null);
    previewM.reset();
    addM.reset();
  };

  const rematch = (field: ImportField, header: string) => {
    const next = { ...preview?.mapping, ...mapping, [field]: header };
    // Only the description can be matched to no column; for code and title
    // an empty choice just drops the match.
    if (header === "" && field !== "description") delete next[field];
    setMapping(next);
    addM.reset();
    previewM.mutate(next);
  };

  const busy = previewM.isPending || addM.isPending;

  return (
    <PageShell
      title="Add a framework"
      subtitle="Upload its requirements as CSV or XLSX, check every row, then confirm. Only your organisation sees it. Requirements arrive not mapped to SCF."
      actions={
        <Link
          href="/catalog/frameworks"
          className={buttonVariants({ variant: "outline", size: "sm" })}
        >
          All frameworks
        </Link>
      }
      data-testid="framework-import-page"
    >
      <form
        className="max-w-xl space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          setMapping({});
          addM.reset();
          previewM.mutate({});
        }}
      >
        {/* Locked while a request is in flight, so an answer can't land
            beside inputs it wasn't made from. */}
        <fieldset className="space-y-4" disabled={busy}>
          <div className="space-y-1.5">
            <label htmlFor={`${ids}-name`} className="text-sm font-medium">
              Framework name
            </label>
            <Input
              id={`${ids}-name`}
              value={name}
              maxLength={200}
              onChange={(e) => {
                setName(e.target.value);
                reset();
              }}
              required
            />
          </div>
          <div className="space-y-1.5">
            <label htmlFor={`${ids}-version`} className="text-sm font-medium">
              Version
            </label>
            <Input
              id={`${ids}-version`}
              value={version}
              maxLength={64}
              onChange={(e) => {
                setVersion(e.target.value);
                reset();
              }}
              required
            />
          </div>
          <div className="space-y-1.5">
            <label htmlFor={`${ids}-file`} className="text-sm font-medium">
              Requirements file
            </label>
            <input
              id={`${ids}-file`}
              type="file"
              accept=".csv,.xlsx,text/csv,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
              className="block w-full text-sm"
              onChange={(e) => {
                setFile(e.target.files?.[0] ?? null);
                setMapping({});
                reset();
              }}
              required
            />
            <p className="text-xs text-muted-foreground">
              A code and a title per requirement, and an optional description.
              The first sheet of a workbook is read. Capped at 5 MiB, 5000 rows
              and 100 columns.
            </p>
          </div>
          <Button type="submit" disabled={!file}>
            {previewM.isPending ? "Reading…" : "Preview"}
          </Button>
        </fieldset>
      </form>

      {previewM.error ? (
        <Alert variant="destructive" className="mt-4">
          <AlertDescription>{previewM.error.message}</AlertDescription>
        </Alert>
      ) : null}

      {preview ? (
        <div className="mt-6 space-y-4" data-testid="framework-import-preview">
          <fieldset className="flex flex-wrap gap-4" disabled={busy}>
            <legend className="mb-1 text-sm font-medium">Columns</legend>
            {FIELDS.map(({ field, label }) => (
              <div key={field} className="space-y-1">
                <label htmlFor={`${ids}-${field}`} className="text-xs">
                  {label}
                </label>
                <Select
                  id={`${ids}-${field}`}
                  value={preview.mapping[field] ?? ""}
                  onChange={(e) => rematch(field, e.target.value)}
                >
                  <option value="">
                    {field === "description" ? "None" : "Choose a column"}
                  </option>
                  {[...new Set(preview.headers.filter(Boolean))].map((h) => (
                    <option key={h} value={h}>
                      {h}
                    </option>
                  ))}
                </Select>
              </div>
            ))}
          </fieldset>

          {preview.missing_fields.length > 0 ? (
            <Alert>
              <AlertDescription>
                Choose the column for: {preview.missing_fields.join(", ")}.
              </AlertDescription>
            </Alert>
          ) : (
            <>
              <p className="text-sm" data-testid="framework-import-summary">
                Headers read from row {preview.header_row}. {preview.accepted}{" "}
                rows accepted, {preview.rejected} rejected.
                {preview.blank_rows > 0
                  ? ` ${preview.blank_rows} blank rows skipped.`
                  : ""}
                {preview.ignored_sheets.length > 0
                  ? ` Other sheets not read: ${preview.ignored_sheets.join(
                      ", ",
                    )}.`
                  : ""}
                {preview.framework.exists
                  ? ` You already have ${preview.framework.name}: ${preview.framework.version} becomes its current version, replacing ${preview.framework.current_version}. It starts with no mappings: those on ${preview.framework.current_version} are not carried over.`
                  : ""}
              </p>
              {addM.error ? (
                <Alert variant="destructive">
                  <AlertDescription>{addM.error.message}</AlertDescription>
                </Alert>
              ) : null}
              <Button
                onClick={() => addM.mutate()}
                // A failed re-preview leaves the last one on screen, matched
                // to other columns than a confirm would now send.
                disabled={busy || previewM.isError || preview.accepted === 0}
              >
                {addM.isPending
                  ? "Adding…"
                  : `Add ${preview.accepted} requirements` +
                    (preview.rejected > 0
                      ? ` and leave out ${preview.rejected} rows`
                      : "")}
              </Button>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Row</TableHead>
                    <TableHead>Code</TableHead>
                    <TableHead>Title</TableHead>
                    <TableHead>Description</TableHead>
                    <TableHead>Result</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {preview.rows.map((r) => (
                    <TableRow key={r.row} data-testid="framework-import-row">
                      <TableCell>{r.row}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {r.code}
                      </TableCell>
                      <TableCell className="whitespace-normal">
                        {r.title}
                      </TableCell>
                      <TableCell className="whitespace-normal text-muted-foreground">
                        {r.description}
                      </TableCell>
                      <TableCell className="whitespace-normal">
                        {r.status === "accepted" ? (
                          "Accepted"
                        ) : (
                          <span className="text-destructive">
                            Rejected: {r.reason}
                          </span>
                        )}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </>
          )}
        </div>
      ) : null}
    </PageShell>
  );
}
