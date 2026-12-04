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

- **D1. `--titles` supplies the framework identity.** When `--framework-slug`
  is empty and the titles YAML declares a `framework_slug`, `LoadSCFWorkbook`
  takes the YAML's slug, name, issuer and version, each only where the
  matching `--framework-*` flag is empty. The slug alone is not enough: for ISO
  27001 the FDI `general-iso-27001-2022` derives version `27001.2022`, while
  `iso27001-2022.yaml` says `2022`. With only the slug defaulted, the import
  lands `27001.2022` as a new version of the bundled `iso27001`, demotes the
  bundled current `2022` to legacy, and `UpsertFramework` overwrites the name
  and issuer. That mutates a global framework for every tenant, which #3132
  forbids. An explicit `--framework-slug` takes nothing from the YAML, because
  that slug may name a different framework. A titles file with no
  `framework_slug` changes nothing. The titles file is read once, by one
  loader that returns its identity and its titles together. Done in the loader
  so the wide and OLIR paths, and the "no Focal Documents row" error, all see
  it. `TestImport_WorkbookWithTitlesLeavesBundledFrameworkAlone` imports a
  framework, then a workbook whose FDI derives a different version, and asserts
  one version, still current, with name and issuer unchanged. It fails (two
  versions, the original legacy) when only the slug is defaulted.
- **D2. Warn, not refuse, on a probable sibling.** `Import` warns when the
  slug has no framework yet and another global framework already carries the
  same issuer (case-insensitive) and version. The warning names the existing
  slug and the flag to pass. Refusing would block a legitimate second
  framework from one issuer and version (a standard published in parts), and
  the warning reaches the operator through the existing `Report.Warnings`
  output. "Same standard" has no canonical key in the catalog; issuer plus
  version is the narrowest signal the stored rows give. A false positive costs
  one line of output. The check has a known miss: it does not catch ISO 27001
  today, because the issuers differ (`ISO` from Focal Documents against
  `ISO/IEC` in the bundled YAML) and so do the versions (`27001.2022` against
  `2022`). D1 is what protects that case, by not deriving a second slug in the
  first place.
- **D3. The warning is after the fact, and says so.** The import commits
  before the operator reads the warning, so the parallel framework already
  exists. The text says that and names the way out: re-import under the right
  slug, then have a maintainer delete the new framework. ADR 0019 allows
  deleting a catalog framework; there is no CLI command for it.
- **D4. Read-only.** The sibling check is two `SELECT`s before the upsert. It
  writes nothing, so frozen-version rules (#1768) are untouched.

- `detection_tier_actual`: manual_review
- `detection_tier_target`: integration
