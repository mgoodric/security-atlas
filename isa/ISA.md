---
phase: climbing
progress: 0
---

# Security Atlas

An open-source, self-hostable GRC platform. Initiative ISA — every epic under
`isa/` inherits the Constraints below and cannot violate them.

The repo already carries its design intent in three places: `CLAUDE.md`
(constitutional principles), `Plans/` (the canvas), and `docs/adr/` (21 ratified
decisions). This file does not restate them. It states what must be **true of
the whole product**, and names what would show each claim false.

## Problem

A solo security leader at a 50–150-person startup runs the entire program
alone: risk register, board reporting, SOC 2, vendor reviews, policies,
exceptions. The tools that exist force a bad trade. SaaS GRC (Vanta, Drata)
hosts your evidence on someone else's infrastructure and prices per framework,
which is exactly the diligence question your own customers will ask you about.
Enterprise GRC (OneTrust, Archer) is licensed and implemented rather than
adopted. Both duplicate controls per framework, so adding ISO to an existing
SOC 2 program means maintaining the same control twice and letting the copies
drift.

## Vision

One control graph, many frameworks, evidence you own. A program run from a
single source of truth where adding a framework is a mapping exercise rather
than a duplication exercise, where the evidence record is append-only so any
past date can be reconstructed, and where the whole thing runs on your own
infrastructure with no paid tier.

## Out of Scope

These are documented failures of existing tools, rejected deliberately.

- Policy template libraries as a feature. Five high-signal templates, not fifty
  placeholders.
- Proprietary collector agents on endpoints. osquery, Fleet, read-only APIs.
- Vanity trust centers, until customers actively demand one.
- "Continuous monitoring" that is 24-hour polling wearing a different name.
  Event-driven where the API allows, and the interval named honestly where not.
- Closed connectors. They defeat the thesis.
- Being a multi-tenant SaaS. Tenancy exists so one operator can separate
  environments, not so we can host other people's evidence.

## Principles

1. **A control is one thing that many frameworks ask for.** Frameworks are
   views over a control graph, never containers that own their own copies.
   Every duplication is future drift.
2. **What was observed and what it means are different stages.** Ingestion
   records; evaluation interprets. A bug in the second must never be able to
   corrupt the first.
3. **The record is append-only, so the past stays reconstructible.** A GRC tool
   whose history can be edited is worth less than a spreadsheet, because the
   spreadsheet does not claim otherwise.
4. **Say what is not covered.** An honest gap is the product. Coverage that
   quietly absorbs an unevidenced control is the failure mode the whole
   category is known for.
5. **AI suggests, humans commit.** Nothing audit-binding leaves the system on a
   model's say-so, and every suggestion carries a citation to the evidence or
   policy it rests on.
6. **Self-hostable means actually self-hostable.** No paid tier, no phone-home,
   no capability that only works if you buy something.

## Constraints

Inherited by every epic. These are the constitutional principles from
`CLAUDE.md`, restated as constraints so an epic can cite them by id. `CLAUDE.md`
remains the authority; if the two disagree, `CLAUDE.md` wins and this file is
the defect.

- C1 · One control, N framework satisfactions. The UCF is a graph with
  STRM-typed edges through SCF anchors. Controls are never duplicated per
  framework.
- C2 · Ingestion and evaluation are separate stages with an append-only
  evidence ledger between them. Evaluation never writes source-of-truth
  evidence.
- C3 · The Evidence SDK exposes one canonical inbound API. The platform-side
  wire surface is always push, whatever the connector does source-side.
- C4 · Scope is multidimensional, not a tree. Cells are tuples over
  (BU × env × geo × cloud × data_class × product).
- C5 · FrameworkScope intersects with control applicability.
  `effective_scope(control, framework) = applicability_expr ∩ framework_scope`.
- C6 · Tenant isolation is enforced at the database layer via RLS on every
  tenant-scoped table, and denies on missing context. Not in application code.
- C7 · SCF is the canonical catalog. Mappings go requirement → SCF anchor,
  never requirement → requirement.
- C8 · OSCAL is the wire format, not the daily data model.
- C9 · Manual evidence is first-class and renders the same surface as
  automated. Lifecycle, ownership and freshness apply equally.
- C10 · Audit-period freezing. A frozen period draws samples only from evidence
  with `observed_at ≤ frozen_at`; live state continues independently.
- C11 · No audit-binding artifact is published without one-click human
  approval. `ai_assisted=true` cannot carry `human_approved=true` without
  `human_approver` set, enforced in schema via the shared
  `ai_assist_human_approver_guard`.
- C13 · These need a human before they merge: `migrations/*`, `isa/*`,
  `.github/workflows/*`, `deploy/*`, `controls/*`, and `internal/auth/*`.
  This repo is PUBLIC, so an unreviewed merge is a published one. A migration
  runs once against real evidence, a workflow runs with the repo's
  credentials, `controls/` is the catalog every framework view is computed
  from, and `internal/auth/` is the tenant boundary C6 says lives in the
  database rather than in application code. A fire may propose changes to any
  of them; merge-on-green does not apply.
- C12 · Local inference is the default. Cloud LLM routing is opt-in per tenant
  and visibly indicated.

## Goal

The v1 success test, unchanged from `CLAUDE.md`: the solo security leader runs
their next SOC 2 audit out of security-atlas, generates the next board pack
from it, and does not reach for Vanta or a spreadsheet to fill a gap.

## Claims

Initiative-level only. Anything true of one feature belongs in that feature's
epic, not here.

- [ ] ISC-1: A real SOC 2 audit is run end to end out of the platform without
      reaching for another tool to fill a gap. **manual · experiential** —
      the claim is about a whole audit cycle with a real auditor, and no
      fixture reproduces that. Falsifier: any point in the cycle where the
      operator exports to a spreadsheet to do the actual work.
- [ ] ISC-2: No control in the catalog is duplicated across frameworks.
      Falsifier: two control rows resolving to the same SCF anchor with
      overlapping framework satisfactions. This is C1 stated as something
      queryable, and it is the invariant most likely to erode quietly as
      frameworks are added.
- [ ] ISC-3: Any past date is reconstructible from the evidence ledger.
      Falsifier: a replay at time T that disagrees with what the platform
      reported at T. Ledger corruption is the failure that would make every
      other claim unfalsifiable, so this one is load-bearing.
- [ ] ISC-4: No audit-binding artifact reaches a customer or auditor without a
      recorded human approver. Falsifier: any published artifact whose row
      carries `ai_assisted=true` and `human_approved=true` with a null
      approver, or any publish path that bypasses the guard entirely.
- [ ] ISC-5: A stranger can self-host it from the public repo without buying
      anything. **manual · external** — the falsifier is another person's
      machine, which this repo cannot reach. Falsifier: any required
      capability behind a paid dependency, a phone-home, or a credential only
      the author has.

## Test Strategy

Naming a probe that does not exist yet is deliberate. `isa/run-probes.sh`, run
by the `ISA · probes` CI job, treats a missing or unrunnable probe as a third
value, not a pass: `isa/check-probes.sh` reports the missing file as MISSING
without blocking, and a probe that exits 3 is skipped as unrunnable. Either way
the claim stays open rather than closing on silence. Leaving them untabled would
have marked them `manual` instead, which would be a false statement about
ISC-2, ISC-3 and ISC-4 — all three are machine-checkable, they are simply
unchecked today.

| isc   | tier    | type | check                                                           | threshold | tool                                       |
| ----- | ------- | ---- | --------------------------------------------------------------- | --------- | ------------------------------------------ |
| ISC-2 | pure    | bash | no SCF anchor carries a control under two framework directories | 0         | `bash isa/probes/no-duplicate-controls.sh` |
| ISC-3 | service | bash | replay at T equals what was reported at T                       | 0         | `bash isa/probes/ledger-replay.sh`         |
| ISC-4 | service | sql  | no published artifact has ai_assisted without a human_approver  | 0         | `bash isa/probes/human-approver-guard.sh`  |

ISC-1 and ISC-5 carry no row on purpose. Both are manual with a stated reason
in the claim itself: ISC-1 is experiential (a whole audit cycle with a real
auditor) and ISC-5 is external (another person's machine). Neither becomes
automatable by wanting it to.

## Anti-claims

- A1: The platform does not claim a control is covered. It claims what
  evidence exists, how fresh it is, and what that leaves uncovered. Coverage is
  the auditor's conclusion, not the tool's.
- A2: The platform does not promise less work. It promises the work is done
  once rather than once per framework.

## Not yet specified

- ~~Whether ISC-2's falsifier can be a probe against a seeded catalog, or
  needs the real SCF import to be meaningful.~~ Answered 2026-10-29 (Matt's
  ruling on #1698): neither. The probe reads the shipped catalog itself,
  `controls/`, with no database.
  - **What a duplicate is.** One control copied per framework onto the same
    SCF anchor, which is what C1 and ADR-0013 forbid. Distinct controls of one
    framework that share an anchor are not duplicates. The five SOC 2
    controls on GOV-02 (`soc2_cc1_1_code_of_conduct`,
    `soc2_cc1_2_board_oversight`, `soc2_cc2_1_information_quality`,
    `soc2_cc5_3_policies_procedures`, `soc2_pi1_1_processing_objectives`) are
    five controls. The falsifier's phrase "overlapping framework
    satisfactions" is read that way: overlapping across frameworks, not
    within one.
  - **Where the framework comes from.** The catalog's layout,
    `controls/<framework>/<bundle>/control.yaml`. It is the only place a
    control's framework is recorded. Neither the bundle format nor the
    `controls` row carries one, and satisfactions come from the anchor alone.
    So the falsifier is one `scf_anchor_id` under two different
    `controls/<framework>/` directories.
  - **How the probe proves itself.** `isa/probes/no-duplicate-controls.sh`
    scans two fixtures on every run before the real catalog
    (`isa/probes/testdata/no-duplicate-controls/`). `holds/` is the GOV-02
    shape and must pass. `false/` adds an `iso27001` copy on GOV-02 and must
    fail. If either answers wrong, the probe exits 3 rather than vouch for
    the catalog.
  - **What it cannot see.** A bundle a tenant uploads carries no framework,
    so a per-framework copy made by upload is invisible to this probe, and to
    the database too. ISC-2 is checked for the shipped catalog only. Covering
    uploads would need a framework attribution on the control, which is a
    feature and not a probe.
- ~~What "audit-binding artifact" enumerates to.~~ Answered 2026-10-29; see
  **Audit-binding artifact** under Language. The schema guard alone cannot
  answer ISC-4. It stops an approval being recorded without an approver, but
  it does not stop an unapproved draft being published. That half belongs to
  each publish path, and `isa/probes/human-approver-guard.sh` tests the paths
  directly.
- How this initiative's epics relate to the 69 v1 slices already merged. The
  slices are history; the epics are current state. The mapping is unwritten.

## Decisions

Ratified decisions live in `docs/adr/` and are not restated here. As of
2026-08-21 there are 21, ADR-0001 through ADR-0021. The ones that most directly
bound the claims above:

| ADR  | Bears on                                                     |
| ---- | ------------------------------------------------------------ |
| 0012 | append-only evidence ledger (C2, ISC-3)                      |
| 0013 | UCF graph, one control N satisfactions (C1, ISC-2)           |
| 0014 | multidimensional scope, FrameworkScope intersection (C4, C5) |
| 0011 | RLS tenant isolation (C6)                                    |
| 0003 | audit-period freeze hash inputs (C10)                        |
| 0006 | board-narrative AI assist (C11)                              |
| 0020 | right to erasure vs the append-only ledger (C2, ISC-3)       |

ADR-0020 is the one to read first when a claim here feels too absolute:
append-only and erasure genuinely conflict, and that ADR is where the conflict
was resolved rather than wished away.

## Language

- **Control** — one requirement the program satisfies, once, regardless of how
  many frameworks ask for it.
- **Satisfaction** — an edge from a control to a framework requirement through
  an SCF anchor. Frameworks have satisfactions; they do not have controls.
- **Evidence** — an observation recorded with an `observed_at`. It is never
  edited, only superseded.
- **Scope cell** — a tuple over the six scope dimensions. Not a node in a tree.
- **FrameworkScope** — the predicate naming what a given framework covers. PCI
  CDE, HIPAA covered systems and the SOC 2 system are three different sets.
- **Audit period** — a window that can be frozen. Once frozen, its sample
  population stops moving.
- **Audit-binding artifact**: anything that leaves the system and that an
  auditor, customer or board relies on. As of 2026-10-29 the set has two
  kinds:
  - _Can carry model-drafted content, so ISC-4 applies:_ questionnaire
    responses (the questionnaire PDF export a customer receives, from
    `questionnaire_answers`) and the board-pack narrative (approved sections
    of `board_narrative_sections`).
  - _Deterministic, with no model output today:_ OSCAL SSP / AP / AR / POA&M
    exports, audit-period freeze bundles, walkthrough exports, and the
    templated board brief. These are audit-binding, but there is nothing for
    the guard to gate yet. The first time one of them takes model-drafted
    text, it joins the first kind.
  - _Not audit-binding:_ surfaces whose AI output stays inside the system
    until a human acts on it. These are `checklist_sections`,
    `mcp_write_proposals` and `questionnaire_mapping_proposals`. They still
    carry the guard, and the ISC-4 probe checks it on every table with the
    three columns.

## Changelog

### 2026-12-23 · ISC-4 probe holds on the questionnaire export

The 2026-10-29 entry below records ISC-4 as false on the questionnaire PDF
export. `questionnaire.PDFItems` now leaves out an AI draft no human approved,
and `isa/probes/human-approver-guard.sh` exits 0 with all three checks run. No
claim changed; ticking ISC-4 is left to review.

### 2026-10-29 · ISC-2/3/4 probes land (security-atlas#1691)

The three probes named in Test Strategy now exist. They were adopted from the
retired engine's August drafts (#1614, #1615, #1616) and rewritten where the
drafts tested a copy of the code rather than the code. The two open questions
they depend on are answered under Not yet specified. No claim changed. The
ISC-2 Test Strategy row now describes the catalog scan Matt ruled for, in
place of the database check it described before.

- ISC-2 holds on `main` today: the shipped catalog has one framework
  directory, `controls/soc2/`. The probe's self-test fixtures show it failing
  on a cross-framework copy and passing on the GOV-02 shape. Ticking the
  claim is left to review.
- ISC-3 is false on `main` (#1699): the evaluation engine's as-of read
  (`ListEvidenceForControlAsOf`) bounds `observed_at` but never
  `ingested_at`. Evidence that arrives late with a backdated `observed_at`
  therefore changes the replay of a date that had already been reported.
- ISC-4 is false on `main` (#1700): the questionnaire PDF export puts
  AI-suggested answers into the document whether or not a human approved
  them.

### 2026-08-21 · initiative ISA written

Written from the repo's own documents rather than from a description of the
product: `CLAUDE.md` supplied the constraints, `docs/adr/` the decisions, and
the v1 success test the goal. No claim here is new intent.

Deliberately five claims, not fifty. The 45 open Plane OEs for this repo were
NOT converted into claims. A Plane OE is a task; a claim is a statement about
the ideal state, and converting one into the other reproduces the queue this
system exists to replace. Work that matters re-derives itself as an unclosed
claim under an epic. Work that does not re-derive was not worth carrying.
