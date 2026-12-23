"use client";

import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { fetchControlNames, type ControlName } from "@/lib/api/control-names";
import { ownControlLabel } from "@/lib/control-label";

/**
 * Names controls by the organisation's own ID (#3344). `ownLabel` answers
 * only for a control that has one, so a caller writes
 * `ownLabel(id) ?? <what it showed before>`. While loading, or for a role
 * that cannot read controls, it answers null.
 */
export function useOwnControlNames() {
  const q = useQuery({
    queryKey: ["control-names"],
    queryFn: fetchControlNames,
  });
  const byId = useMemo(
    () =>
      new Map<string, ControlName>(
        (q.data?.controls ?? [])
          .filter((c) => c.org_control_id)
          .map((c) => [c.id, c]),
      ),
    [q.data],
  );
  const ownLabel = useCallback(
    (id: string | null | undefined) =>
      ownControlLabel(id ? byId.get(id) : null),
    [byId],
  );
  const ownId = useCallback(
    (id: string | null | undefined) =>
      (id && byId.get(id)?.org_control_id) || null,
    [byId],
  );
  return { ownLabel, ownId, names: q.data?.controls };
}
