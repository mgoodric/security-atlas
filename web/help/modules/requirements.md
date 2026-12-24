---
id: requirements
title: Frameworks and requirements
routes: [/requirements, /catalog/frameworks]
terms:
  [requirement, anchor, strm, org-mapping, coverage-strength, confidence-band]
diagrams: []
---

A requirement is one line of a framework, such as a single SOC 2
criterion, that an auditor checks you against. You don't build a control
for each requirement. The requirement maps to SCF anchors, and your
controls sit on those anchors, so one control can satisfy requirements in
several frameworks. This page shows that chain for one requirement.

## Coverage

The coverage number runs from 0 to 1. For each anchor, the strength of
its mapping is multiplied by how effective your best control on that
anchor has proved in evaluation, and the requirement takes the best
path. The band names the result: **uncovered** when nothing contributes,
**weak** below 0.5, **partial** from 0.5, and **strong** from 0.8. If
your framework scope's Statement of Applicability excludes the
requirement, the page says so and shows the justification.

## Mappings

**Catalog mappings** come from the published crosswalk. Each shows its
STRM relationship (equal, subset, superset or overlapping) and its
strength. **Org mappings** are your organisation's own, with the
rationale, source, author and date; they count toward your coverage
only. A control credited only through an org mapping is marked, so you
can see how much of the coverage rests on your own claims.

The controls listed are yours on those anchors. Open one to see its
evidence.

## Frameworks

The **Frameworks** page lists the bundled frameworks and any your
organisation added. Open a version to read its requirements; one that no
mapping ties to an SCF control reads "Not mapped".

**Add framework** takes a CSV or XLSX file with a code and a title for
each requirement, and an optional description. Preview it: every row is
listed as accepted or rejected with the reason, a column that isn't
recognised can be chosen by hand, and nothing is saved until you confirm.
Only your organisation sees the framework, and it can't take a bundled
framework's name. A version is never edited: to correct one, upload the
whole list again under the same name with a new version.

**Rename** and **Remove** work on a framework you added while nothing uses
it: no control names it, and no framework scope, audit period, control
import, custom mapping, board pack or board brief refers to it. Otherwise
the page lists what uses it. Every board pack and brief lists the current
frameworks, so one generated after an upload keeps that framework for good.
Removing a version that is current makes the newest remaining one current.
Removal also drops retired mappings and posture targets, and can't be
undone. Bundled frameworks can't be changed.

## Who can do what

- **Read this page**: everyone in your organisation.
- **Add, rename or remove a framework**: admins and GRC engineers.
- **Add or retire an org mapping**: admins and GRC engineers, from the
  Audited under report.
- **Change a catalog mapping**: no one here. The crosswalk comes from
  the SCF release.
