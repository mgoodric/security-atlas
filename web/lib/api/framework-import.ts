// #3219 — the organisation's own frameworks: list, browse and upload.

import { APIError } from "./base";
import { upstreamErrorMessage, upstreamErrorText } from "./_shared";

export type FrameworkVersionSummary = {
  id: string;
  version: string;
  status: string;
};

export type FrameworkSummary = {
  id: string;
  name: string;
  slug: string;
  issuer: string;
  organisation_owned?: boolean;
  latest_version_id?: string;
  versions?: FrameworkVersionSummary[];
};

export type VersionRequirement = {
  id: string;
  code: string;
  title: string;
  body: string;
  mapped: boolean;
  // An org mapping was not carried over to the current SCF release (#3220).
  needs_remap: boolean;
};

export type VersionRequirements = {
  framework: FrameworkSummary;
  version: FrameworkVersionSummary;
  requirements: VersionRequirement[];
  // The current SCF release, null when none is current.
  scf_release: string | null;
};

export type ImportField = "code" | "title" | "description";

export type ImportRow = {
  row: number;
  code: string;
  title: string;
  description: string;
  status: "accepted" | "rejected";
  reason?: string;
};

export type ImportPreview = {
  headers: string[];
  header_row: number;
  mapping: Partial<Record<ImportField, string>>;
  missing_fields: ImportField[];
  rows: ImportRow[];
  accepted: number;
  rejected: number;
  blank_rows: number;
  ignored_sheets: string[];
  preview_sha256: string;
  framework: {
    name: string;
    version: string;
    exists: boolean;
    current_version?: string;
  };
};

export type ImportedFramework = {
  framework_version_id: string;
  requirements: number;
  rejected: number;
};

export type ImportUpload = {
  file: File;
  name: string;
  version: string;
  // Hand-matched columns; a field left out is recognised by the platform and
  // an empty header means the file has no column for it.
  mapping: Partial<Record<ImportField, string>>;
};

async function json<T>(res: Response): Promise<T> {
  if (!res.ok) {
    throw new APIError(res.status, await upstreamErrorMessage(res));
  }
  return (await res.json()) as T;
}

export async function listFrameworksWithVersions(): Promise<
  FrameworkSummary[]
> {
  const res = await fetch("/api/frameworks?include=versions");
  return (await json<{ frameworks: FrameworkSummary[] }>(res)).frameworks;
}

export async function getVersionRequirements(
  versionId: string,
): Promise<VersionRequirements> {
  return json(
    await fetch(
      `/api/frameworks/versions/${encodeURIComponent(versionId)}/requirements`,
    ),
  );
}

export function importForm(
  upload: ImportUpload,
  previewSha256?: string,
): FormData {
  const form = new FormData();
  form.set("file", upload.file);
  form.set("name", upload.name);
  form.set("version", upload.version);
  for (const [field, header] of Object.entries(upload.mapping)) {
    if (header !== undefined) form.append("column_map", `${field}=${header}`);
  }
  if (previewSha256) form.set("preview_sha256", previewSha256);
  return form;
}

export async function previewFramework(
  upload: ImportUpload,
): Promise<ImportPreview> {
  return json(
    await fetch("/api/frameworks/imports/preview", {
      method: "POST",
      body: importForm(upload),
    }),
  );
}

export async function addFramework(
  upload: ImportUpload,
  previewSha256: string,
): Promise<ImportedFramework> {
  return json(
    await fetch("/api/frameworks/imports", {
      method: "POST",
      body: importForm(upload, previewSha256),
    }),
  );
}

// #3327 — rename or remove one of the organisation's own frameworks.

export type FrameworkUse = {
  kind: string;
  count: number;
  names: string[];
};

export type FrameworkRemoval = {
  framework: string;
  // What the delete request restates.
  confirm: string;
  // What this answer listed; the delete request restates it too.
  digest: string;
  whole_framework: boolean;
  versions: string[];
  requirements: number;
  retired_mappings: number;
  targets: number;
  new_current?: string;
  uses: FrameworkUse[];
  way_out?: string;
};

// What to remove: a whole framework, or one version of it.
export type FrameworkTarget = { frameworkId: string } | { versionId: string };

// A refused change carries what uses the framework.
export class FrameworkInUseError extends Error {
  constructor(
    message: string,
    public removal: FrameworkRemoval,
  ) {
    super(message);
  }
}

function targetPath(target: FrameworkTarget): string {
  return "frameworkId" in target
    ? `/api/frameworks/${encodeURIComponent(target.frameworkId)}`
    : `/api/frameworks/versions/${encodeURIComponent(target.versionId)}`;
}

async function changed(res: Response): Promise<void> {
  if (res.ok) return;
  if (res.status === 409) {
    const body = await res
      .clone()
      .json()
      .catch(() => null);
    if (body?.uses?.length) {
      throw new FrameworkInUseError(
        upstreamErrorText(res.status, body, "this framework is in use"),
        body as FrameworkRemoval,
      );
    }
  }
  throw new APIError(res.status, await upstreamErrorMessage(res));
}

export async function previewRemoval(
  target: FrameworkTarget,
): Promise<FrameworkRemoval> {
  return json(await fetch(`${targetPath(target)}/removal`, { method: "POST" }));
}

export async function renameFramework(
  frameworkId: string,
  name: string,
): Promise<void> {
  await changed(
    await fetch(targetPath({ frameworkId }), {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name }),
    }),
  );
}

export async function removeFramework(
  target: FrameworkTarget,
  shown: Pick<FrameworkRemoval, "confirm" | "digest">,
): Promise<void> {
  const query = new URLSearchParams({
    confirm: shown.confirm,
    digest: shown.digest,
  });
  await changed(
    await fetch(`${targetPath(target)}?${query}`, { method: "DELETE" }),
  );
}
