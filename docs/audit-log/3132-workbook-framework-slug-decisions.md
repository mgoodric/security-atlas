# Issue #3132 — Workbook crosswalk import and the framework slug

A wide SCF workbook names its framework from the Focal Documents sheet
(`general-aicpa-tsc-2017`), while the bundled YAML uses `soc2`. Importing the
workbook without `--framework-slug` therefore created a second SOC 2
framework beside the bundled one.

Reproduced at the loader: a workbook whose Focal Documents row gives
`general-aicpa-tsc-2017`, loaded with `--titles data/crosswalks/soc2-tsc-2017.yaml`
and no `--framework-slug`, returned `FrameworkSlug == "general-aicpa-tsc-2017"`
(the "derived" case in `TestLoadSCFWorkbook_FrameworkSlugUnchanged`).

## Decisions

- **D1. `--titles` supplies the default slug.** `LoadSCFWorkbook` reads
  `framework_slug` from the titles file when `--framework-slug` is empty. An
  explicit `--framework-slug` still wins; a titles file with no
  `framework_slug` changes nothing. Done in the loader so the wide and OLIR
  paths, and the "no Focal Documents row" error, all see it.
- **D2. Warn, not refuse, on a probable sibling.** `Import` warns when the
  slug has no framework yet and another global framework already carries the
  same issuer (case-insensitive) and version. The warning names the existing
  slug and the flag to pass. Refusing would block a legitimate second
  framework from one issuer and version (a standard published in parts), and
  the warning reaches the operator through the existing `Report.Warnings`
  output. "Same standard" has no canonical key in the catalog; issuer plus
  version is the narrowest signal the stored rows give. A false positive costs
  one line of output.
- **D3. Read-only.** The check is two `SELECT`s before the upsert. It writes
  nothing, so frozen-version rules (#1768) are untouched.

- `detection_tier_actual`: none
- `detection_tier_target`: integration
