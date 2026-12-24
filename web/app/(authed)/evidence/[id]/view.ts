// #2137 — pure helpers for the `/evidence/[id]` detail page. No React, so
// the node-only vitest tier covers them.

import type { EvidenceResultEnum } from "@/lib/api/evidence";

import { prettyJSON } from "../format";

export type ResultBadgeVariant = "pass" | "critical" | "warning" | "secondary";

// Evidence results are pass | fail | na | inconclusive (DB CHECK); there is
// no `excepted` evidence result.
const RESULT_BADGE: Record<EvidenceResultEnum, ResultBadgeVariant> = {
  pass: "pass",
  fail: "critical",
  inconclusive: "warning",
  na: "secondary",
};

export function resultBadgeVariant(result: string): ResultBadgeVariant {
  return RESULT_BADGE[result as EvidenceResultEnum] ?? "secondary";
}

// safeHttpUrl returns the URL only when it parses as absolute http(s), so
// no other scheme (javascript:, data:) can reach an href.
export function safeHttpUrl(raw: unknown): string | null {
  if (typeof raw !== "string" || raw === "") return null;
  try {
    const u = new URL(raw);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : null;
  } catch {
    return null;
  }
}

export type Attestation = {
  attestor: string | null;
  statement: string | null;
  supportingUri: string | null;
};

// What admitted the attestor (#3256), as a phrase for the audit view.
const AUTHORIZED_BY: Record<string, string> = {
  owner_role: "Holds the control's owner role",
  assigned_owner: "Is the control's assigned owner",
  admin: "Admin override (holds neither)",
};

export type AttestationBasis = {
  allowedBy: string;
  selfAssigned: boolean;
};

// attestationBasis reads what the platform recorded about why the attestor
// was admitted. It reads only records the attest form wrote
// (ingestion_path "manual_upload"), so a pushed payload claiming a basis is
// not shown as the platform's. Records from before 1.4.0 have none: null.
export function attestationBasis(
  payload: unknown,
  ingestionPath: string,
): AttestationBasis | null {
  if (ingestionPath !== "manual_upload") return null;
  if (payload === null || typeof payload !== "object") return null;
  const p = payload as Record<string, unknown>;
  const by = p.authorized_by;
  if (typeof by !== "string" || !Object.hasOwn(AUTHORIZED_BY, by)) return null;
  return {
    allowedBy: AUTHORIZED_BY[by],
    selfAssigned: p.self_assigned_owner === true,
  };
}

// isManualAttestation matches every manual.attestation kind
// (`manual.attestation.v1` today).
export function isManualAttestation(kind: string | null): boolean {
  return kind !== null && kind.startsWith("manual.attestation");
}

// attestationFields reads the manual.attestation payload fields. Missing or
// non-string fields come back null; supporting_uri keeps its raw text (the
// page decides whether it is safe to link).
export function attestationFields(payload: unknown): Attestation {
  const p =
    payload !== null && typeof payload === "object"
      ? (payload as Record<string, unknown>)
      : {};
  const str = (v: unknown) => (typeof v === "string" && v !== "" ? v : null);
  return {
    attestor: str(p.attestor),
    statement: str(p.statement),
    supportingUri: str(p.supporting_uri),
  };
}

// payloadText is what the payload card shows. A withheld payload shows the
// platform's note, so it does not read as an empty one.
export function payloadText(ev: {
  payload: unknown;
  payload_withheld?: string;
}): string {
  return ev.payload_withheld ?? prettyJSON(ev.payload);
}
