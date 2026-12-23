// Slice 482 — requirement coverage view binding.
//
// Binds GET /v1/requirements/{id}/coverage (slice 008 forward traversal,
// extended by slice 482 with the additive `coverage_strength` +
// `confidence_band` rollup). The endpoint returns the global catalog
// requirement + its SCF anchors (each with the STRM edge strength) and
// the tenant's RLS-scoped controls, plus the server-computed rollup. The
// frontend NEVER computes coverage_strength itself (P0-482-4) — it
// renders the backend's number and band verbatim.

import { apiFetch, bffControlFetch } from "./_shared";
import type { EdgeOrigin, OverlayProvenance } from "./org-mapping";

// RequirementAnchorWire mirrors `anchorWire` in
// internal/api/ucfcoverage/handlers.go (the edge-bearing form returned by
// RequirementCoverage). `relationship_type` is an open STRM string by
// design (the DB enum has five values; render verbatim).
export type RequirementAnchorWire = {
  id: string;
  scf_id: string;
  family: string;
  name: string;
  description?: string;
  edge_id?: string;
  relationship_type?: string;
  strength?: number;
  source_attribution?: string;
  // "catalog", or "overlay" when the path is the tenant's own org mapping
  // (#1798).
  origin?: EdgeOrigin;
  rationale?: string;
  // The org mapping's source, author and date; set only on an overlay row
  // (#1800).
  overlay?: OverlayProvenance;
};

// RequirementPointOfFocusWire mirrors soc2import.PointOfFocus: one SOC 2
// point of focus and the SCF anchors the source mapped it to.
export type RequirementPointOfFocusWire = {
  code: string;
  scf_anchors: string[];
};

// RequirementControlWire mirrors `controlWire` (the RLS-scoped controls[]
// rows) in the same handler.
export type RequirementControlWire = {
  id: string;
  bundle_id: string;
  version: number;
  scf_id?: string;
  scf_anchor_id?: string;
  /** #3216: the organisation's own control ID; absent when it has none. */
  org_control_id?: string;
  title: string;
  control_family: string;
  implementation_type: string;
  owner_role: string;
  lifecycle_state: string;
  freshness_class?: string;
};

// ConfidenceBand mirrors the Go ConfidenceBand vocabulary
// (internal/api/ucfcoverage/rollup.go). Open-ended union with a string
// fallback would be over-defensive; the backend enum is closed.
//
// `excluded` (#1788) is not a coverage bucket: the tenant's activated
// framework-scope revision excludes the requirement, and `exclusion`
// carries the justification.
export type RequirementConfidenceBand =
  | "uncovered"
  | "weak"
  | "partial"
  | "strong"
  | "excluded";

// RequirementExclusion mirrors `exclusionWire` in
// internal/api/ucfcoverage/requirement_coverage.go.
export type RequirementExclusion = {
  framework_scope_id: string;
  justification: string;
  implementation_ref?: string;
  decided_at: string;
};

// RequirementCoverage mirrors the slice 482 response. The two rollup
// fields are ALWAYS present (additive, never omitempty on the wire):
//   - coverage_strength: server-computed best-satisfying-path score in
//     [0, 1] over the requirement's anchors × the tenant's evaluated
//     state. 0 when the tenant has no in-scope evaluated coverage.
//   - confidence_band: the named bucket the score falls into.
export type RequirementCoverage = {
  // The version the requirement belongs to (#3220).
  framework: {
    slug: string;
    name: string;
    version: string;
    version_id: string;
    organisation_owned: boolean;
  };
  // The SCF release the read was pinned to.
  scf_release: string | null;
  requirement: {
    id: string;
    code: string;
    title: string;
    body?: string;
    // SOC 2 points of focus rolled up onto this criterion (#1731). Omitted
    // when there are none; metadata only, never counted as requirements.
    points_of_focus?: RequirementPointOfFocusWire[];
  };
  anchors: RequirementAnchorWire[];
  controls: RequirementControlWire[];
  coverage_strength: number;
  confidence_band: RequirementConfidenceBand;
  // Null unless the activated scope revision excludes the requirement.
  exclusion: RequirementExclusion | null;
};

// ----- server-side fn (called by the BFF route handler) -----

export async function getRequirementCoverage(
  bearer: string,
  requirementID: string,
): Promise<RequirementCoverage> {
  const res = await apiFetch(
    `/v1/requirements/${encodeURIComponent(requirementID)}/coverage`,
    bearer,
  );
  return (await res.json()) as RequirementCoverage;
}

// ----- browser-side fn (hits the BFF under /api/requirements/**) -----

export function fetchRequirementCoverage(
  requirementID: string,
): Promise<RequirementCoverage> {
  return bffControlFetch<RequirementCoverage>(
    `/api/requirements/${encodeURIComponent(requirementID)}/coverage`,
  );
}
