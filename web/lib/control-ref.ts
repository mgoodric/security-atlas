// #3344 — the audit workspace's "Add a control by id" box. It takes a UUID
// as before, or an ID a person knows: the organisation's own control ID, an
// SCF code or a bundle ID. An ID that names two controls is never resolved
// to one of them; the caller asks which.

import {
  fetchMyControlsPage,
  type ControlWithState,
} from "@/lib/api/controls-list";

export type ControlRefMatch = Pick<
  ControlWithState,
  "id" | "title" | "scf_id" | "bundle_id" | "org_control_id"
>;

export type ControlRefResult =
  | { kind: "one"; id: string }
  | { kind: "many"; matches: ControlRefMatch[]; total: number }
  | { kind: "none" };

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const MATCH_LIMIT = 20;

export async function resolveControlRef(
  ref: string,
): Promise<ControlRefResult> {
  // A UUID names one record, a superseded version included, which the
  // active-only lookup below would not find.
  if (UUID.test(ref)) return { kind: "one", id: ref };
  const page = await fetchMyControlsPage({ ref, limit: String(MATCH_LIMIT) });
  const matches = page.controls ?? [];
  const total = Math.max(page.total ?? 0, matches.length);
  if (total === 0 || matches.length === 0) return { kind: "none" };
  if (total === 1) return { kind: "one", id: matches[0].id };
  return { kind: "many", matches, total };
}
