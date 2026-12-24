// #3349 — which mappings a carry-over offers and ticks.

import type { CarryPlan, OverlayEdge } from "@/lib/api/framework-mapping";

/** carryable are the mappings the platform accepts from this answer. */
export function carryable(plan: CarryPlan): OverlayEdge[] {
  return [...plan.unchanged, ...plan.changed.flatMap((r) => r.mappings)];
}

/** olderRelease: the mapping will not count until it is remapped. */
export function olderRelease(m: OverlayEdge, release: string | null) {
  return release !== null && m.scf_release !== release;
}

/**
 * defaultTicks ticks only mappings whose requirement text is unchanged and
 * that are on the current SCF release.
 */
export function defaultTicks(plan: CarryPlan, release: string | null) {
  return new Set(
    plan.unchanged.filter((m) => !olderRelease(m, release)).map((m) => m.id),
  );
}

/**
 * chosen are the ticked mappings the latest answer still offers. A mapping
 * that appeared after the person first looked is not in picked until they
 * tick it.
 */
export function chosen(plan: CarryPlan, picked: ReadonlySet<string>) {
  return carryable(plan)
    .map((m) => m.id)
    .filter((id) => picked.has(id));
}
