// #3220 — map an organisation's own requirements to SCF anchors. The
// mappings are overlay edges (/v1/mapping-overlays); these are the browser
// calls the framework and requirement pages make.

import { APIError } from "./base";
import { bffControlFetch, upstreamErrorMessage } from "./_shared";

export interface OverlayEdge {
  id: string;
  framework_requirement_id: string;
  scf_release: string;
  anchor_code: string;
  relationship_type: string;
  strength: number;
  rationale: string;
  source_ref: string;
}

export interface ImportOutcome {
  written: boolean;
  created: { row: number }[];
  rejected: { row: number; line: number; reason: string }[];
}

/** Plain-language help for each relationship, read requirement first. */
export const RELATIONSHIP_HELP: Record<string, string> = {
  equal: "The requirement and the SCF control ask for the same thing.",
  subset_of:
    "The requirement asks for less than the SCF control covers: it is one part of the control.",
  superset_of:
    "The requirement asks for more than the SCF control covers: you probably need another anchor too.",
  intersects_with: "They overlap: each asks for something the other does not.",
};

export function fetchRequirementMappings(
  framework: string,
  requirementCode: string,
): Promise<{ overlay_edges: OverlayEdge[] }> {
  const qs = new URLSearchParams({ framework, requirement: requirementCode });
  return bffControlFetch(`/api/mapping-overlays?${qs.toString()}`);
}

export async function retireMapping(id: string, reason: string): Promise<void> {
  const res = await fetch(
    `/api/mapping-overlays/${encodeURIComponent(id)}/retire`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ reason }),
    },
  );
  if (!res.ok) {
    throw new APIError(res.status, await upstreamErrorMessage(res));
  }
}

/**
 * importMappings uploads a CSV or YAML file of mappings. A refusal that
 * names rows (422) resolves with them; any other refusal throws.
 */
export async function importMappings(file: File): Promise<ImportOutcome> {
  const form = new FormData();
  form.set("file", file);
  const res = await fetch("/api/mapping-overlays/import", {
    method: "POST",
    body: form,
  });
  if (!res.ok && res.status !== 422) {
    throw new APIError(res.status, await upstreamErrorMessage(res));
  }
  return (await res.json()) as ImportOutcome;
}

/**
 * splitMappings sorts a requirement's active edges. current: on the current
 * SCF release. stale: on an older release with no current edge on the same
 * code, so not carried over. twins: the older-release originals of carried
 * edges, retired together with them.
 */
export function splitMappings(edges: OverlayEdge[], release: string | null) {
  const current = edges.filter((e) => !release || e.scf_release === release);
  const older = edges.filter((e) => release && e.scf_release !== release);
  const codes = new Set(current.map((e) => e.anchor_code));
  return {
    current,
    stale: older.filter((e) => !codes.has(e.anchor_code)),
    twins: (edge: OverlayEdge) =>
      older.filter((e) => e.anchor_code === edge.anchor_code),
  };
}
