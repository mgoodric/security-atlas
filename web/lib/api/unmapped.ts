// #3215 — browser-side client for the controls not mapped yet and the two
// ways to settle one. Every call goes through a BFF route under /api that
// forwards the caller's own bearer.

import { bffControlFetch, bffPostJSON } from "./_shared";
import type { components } from "./generated/openapi";

type Schemas = components["schemas"];

export type UnmappedControl = Schemas["UnmappedControl"];
export type UnmappedResponse = Schemas["UnmappedResponse"];
export type ControlSuggestions = Schemas["ControlSuggestions"];
export type SettleResult = Schemas["SettleResult"];
export type ControlVersionsResponse = Schemas["ControlVersionsResponse"];

const controlPath = (id: string) => `/api/controls/${encodeURIComponent(id)}`;

export function fetchUnmappedControls(): Promise<UnmappedResponse> {
  return bffControlFetch<UnmappedResponse>("/api/controls/unmapped");
}

export function fetchAnchorSuggestions(
  id: string,
): Promise<ControlSuggestions> {
  return bffControlFetch<ControlSuggestions>(
    `${controlPath(id)}/anchor-suggestions`,
  );
}

export function mapControl(
  id: string,
  scfID: string,
  scfRelease: string,
  answer: { fit: "exact" } | { fit: "partial"; note: string },
): Promise<SettleResult> {
  return bffPostJSON<SettleResult>(`${controlPath(id)}/anchor`, {
    scf_id: scfID,
    scf_release: scfRelease,
    anchor_fit: answer.fit,
    ...(answer.fit === "partial" ? { anchor_fit_note: answer.note } : {}),
  });
}

export function confirmNoFit(id: string, note: string): Promise<SettleResult> {
  return bffPostJSON<SettleResult>(`${controlPath(id)}/no-fit`, { note });
}

// noteAuthors false skips note_by and note_at, which only the History tab
// shows (#3373).
export function fetchControlVersions(
  id: string,
  { noteAuthors = true }: { noteAuthors?: boolean } = {},
): Promise<ControlVersionsResponse> {
  const query = noteAuthors ? "" : "?note_authors=false";
  return bffControlFetch<ControlVersionsResponse>(
    `${controlPath(id)}/versions${query}`,
  );
}
