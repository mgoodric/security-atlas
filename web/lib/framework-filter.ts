// #3221 — the framework filter on /controls and /audits. Its options are the
// frameworks loaded on the install plus the organisation's own, keyed by
// slug, which is what URLs and saved views carry. Pure, vitest-pinned.

import type { FrameworkSummary } from "@/lib/api/framework-import";

const ALL = "all";

/**
 * Values the fixed filter lists offered that are not the bundled framework's
 * slug, so a link or saved view holding one still finds the framework.
 */
const LEGACY_FRAMEWORK_SLUGS: Record<string, string> = {
  pci_dss: "pcidss",
  hipaa: "hipaa_security_rule",
};

/**
 * One option per loaded slug under "All frameworks". An organisation's
 * framework that shares a slug with a bundled one is one option, named as
 * the organisation's.
 */
export function frameworkFilterOptions(
  frameworks: FrameworkSummary[],
  exclude: string[] = [],
): { value: string; label: string }[] {
  const bySlug = new Map<string, string>();
  const ownLast = [...frameworks].sort(
    (a, b) => Number(!!a.organisation_owned) - Number(!!b.organisation_owned),
  );
  for (const f of ownLast) {
    if (!exclude.includes(f.slug)) bySlug.set(f.slug, f.name);
  }
  return [
    { value: ALL, label: "All frameworks" },
    ...Array.from(bySlug, ([value, label]) => ({ value, label })).sort((a, b) =>
      a.label.localeCompare(b.label),
    ),
  ];
}

/**
 * The pill's options before the framework list has loaded, or when it failed:
 * the value in force is offered under its own name, so the list is never
 * narrowed by a filter the pill does not show.
 */
export function unloadedFrameworkOptions(
  selected: string,
): { value: string; label: string }[] {
  const all = frameworkFilterOptions([]);
  return selected === ALL
    ? all
    : [...all, { value: selected, label: selected }];
}

/** Whether a URL or saved-view value names no framework in the loaded list. */
export function namesNoFramework(
  raw: string,
  options: { value: string }[],
): boolean {
  return !!raw && raw !== ALL && resolveFrameworkFilter(raw, options) === ALL;
}

/**
 * The filter value a URL or saved view asks for. A loaded slug is itself; an
 * old fixed-list value reads as the bundled framework it named. Once the
 * options are known, a value naming none of them reads as "all", so the list
 * is never narrowed by a filter the pill cannot show. Pass no options while
 * they are loading.
 */
export function resolveFrameworkFilter(
  raw: string,
  options?: { value: string }[],
): string {
  if (!raw || raw === ALL) return ALL;
  const loaded = options && new Set(options.map((o) => o.value));
  if (loaded?.has(raw)) return raw;
  const slug = LEGACY_FRAMEWORK_SLUGS[raw] ?? raw;
  return !loaded || loaded.has(slug) ? slug : ALL;
}

// TEST ONLY (atlas#3380 measurement); never merged.
