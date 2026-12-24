// #3327 — the wording of what uses a framework and what goes with it.

import type { FrameworkRemoval } from "@/lib/api/framework-import";

const USES: Record<string, [string, string]> = {
  controls: ["control", "controls"],
  framework_scopes: ["framework scope", "framework scopes"],
  audit_periods: ["audit period", "audit periods"],
  control_imports: ["control import", "control imports"],
  custom_mappings: ["custom mapping", "custom mappings"],
  board_packs: ["board pack", "board packs"],
  board_briefs: ["board brief", "board briefs"],
};

export function describeUse(kind: string, count: number): string {
  const [one, many] = USES[kind] ?? [kind, kind];
  return `${count} ${count === 1 ? one : many}`;
}

function counted(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}

export function goesWith(r: FrameworkRemoval): string[] {
  const lines = [
    `${r.whole_framework ? `${r.framework}, with its ` : ""}${
      r.versions.length === 1 ? "version" : "versions"
    } ${r.versions.join(", ")}`,
    counted(r.requirements, "requirement"),
  ];
  if (r.retired_mappings > 0) {
    lines.push(
      `${counted(
        r.retired_mappings,
        "retired mapping",
      )}, with any remap history`,
    );
  }
  if (r.targets > 0) lines.push(counted(r.targets, "posture target"));
  return lines;
}
