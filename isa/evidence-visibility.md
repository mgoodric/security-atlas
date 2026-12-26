---
phase: specified
progress: 0
---

# Evidence visibility

Epic ISA. Inherits the Constraints in `isa/ISA.md` and cannot violate them.

## Problem

"Which evidence records does control C see, as of when" has no single
answer in the code. The rule (`GLOSSARY.md`, **Evidence visibility**) is
copied by hand into 13 reader queries under `internal/db/queries/`, and 31
Go call sites each pick the kind arrays, horizon and amended ids those
queries take, from six resolvers in `internal/evidence/routed` and
`internal/evidence/unbound`. `internal/audit/authz_attrs.go` holds a third
copy in Go.

Every change to the rule has had to find all the copies. #1699 (bound
`ingested_at`), #2931 (one read rule for `control_ref`, which needed two
follow-up fixes inside its own PR), #3037 (exceptions at the horizon) and
#3038 (one clock) each touched between 10 and 26 files. The copies that were
missed are still there:

- The citation resolver (`internal/evidencesummary/periodstore.go`,
  `ResolveBeforeHorizon`) reads a frozen period's evidence without the
  records a freeze revision amended in, so a citation to amended evidence
  does not resolve.
- Two readers of one frozen period disagree. The period's control state
  (`ListEvidenceForPeriodControl`) and the population draw
  (`ListPopulationEvidenceIDs`) reach a control by `control_id` and unbound
  kind only. The period evidence set and the citation resolver
  (`ListEvidenceRecordsByControlBeforeHorizon`) also reach it by
  `control_ref`. #2470 D2 chose the narrower set for auditor-scoped reads;
  nothing chose for the period's own readers to disagree.
- Three horizons still come from the app clock (`time.Now()`), after #3038
  made the database clock the only one.

This is C10 failing slowly: not by a frozen period drifting, but by two
readers of the same frozen period giving different answers.

## Vision

A reader names a control and a **Vantage** (live, an instant, a period at a
revision, a population) and gets the evidence that control sees from there.
It never picks a kind array, a horizon or an amended-id list. Changing the
rule is a change in one module, and a test fails if a reader decides it
anywhere else.

## Out of Scope

- Which evaluation row is a control's latest state at T (`control_evaluations`,
  replay rows vs live rows). Same vantage, different question.
- Which exceptions are in force at T. Same vantage, different question.
- Moving the predicate into a Postgres function. The SQL text stays in the
  sqlc queries; one module decides what every query is bound with. A
  function is a later step, only after `EXPLAIN` shows the planner still
  inlines it and keeps the `control_id` index.
- Eval's own post-query filters: `ingestedBy` (redundant with the SQL bound,
  removable once ISC-1 holds) and `recordsOfKind` (a per-query kind filter,
  not visibility).
- Changing what replay sees. A replay of an instant reads today's routed
  kinds by decision (#2924 D5); that is a property of the instant vantage,
  not a defect.

## Constraints

- **Consolidation changes no reader's row set.** A characterization test
  (`internal/evidence/visibility`, integration tier, enrolled in
  `scripts/integration-shards.txt`) pins the row set every current call site
  returns over one fixture ledger: an owned kind, a routed kind after the
  cutover, a routed kind before it amended in by a revision, an unbound kind,
  a `control_ref`-only row with no kind, a backdated row, a late-ingested row
  and an amended row. It lands green on `main` before any caller moves, and
  ISC-1 lands with it unchanged. Behaviour changes are ISC-2, ISC-3 and ISC-4,
  one claim each.
- **The caller owns the transaction.** Visibility reads run on the caller's
  querier. The freeze lock, `DBClockNow` and the RLS tenant context are
  transaction-scoped (#3038), and a module that opened its own transaction
  would read past all three.
- **The live path never reads `audit_periods`** (slice 028 AC-5,
  `TestLiveEvaluation_UnaffectedByFreeze`). A shared module is allowed; a live
  vantage that touches the period tables is not.
- **The auditor-scoped split is named, not inferred.** Until ISC-3 settles it,
  a period or population vantage states whether it is auditor-scoped, and the
  definition cites #2470 D2. Which caller is asking never decides it.

## Goal

Every reader of evidence for a control asks one module, from a named vantage,
and every reader of one frozen period at one revision gets the same answer.

## Claims

Order: ISC-1 first. ISC-2 and ISC-4 after it, in either order. ISC-3 last,
because its direction is the only decision here that changes what an auditor
sees.

### V1 · One rule

- [ ] ISC-1: Every read of evidence for a control decides visibility in one
      module. Falsifier: a query under `internal/db/queries/` that carries the
      visibility predicate outside the allowlisted, byte-identical canonical
      fragments, or non-test Go outside that module that binds
      `RoutedKinds` or `UnboundKinds`, or reimplements the rule (as
      `internal/audit/authz_attrs.go` does today).

### V2 · Readers of a frozen period agree

- [ ] ISC-2: A citation to evidence that a freeze revision amended into a
      period resolves. Falsifier: a record amended into a frozen period at
      revision N that the period's citation resolver, reading revision N,
      reports as outside the period.
- [ ] ISC-3: At one revision, every reader of a frozen period sees the same
      evidence for a control. Falsifier: one fixture ledger, one frozen period,
      one revision, on which the period's control state, the period evidence
      set, the population draw and the citation resolver return different
      record sets for the same control. Which set they converge on is decided
      when this claim is worked, against #2470 D2.

### V3 · One clock

- [ ] ISC-4: Every evidence horizon is read from the database clock.
      Falsifier: a vantage whose horizon comes from the application clock, or
      an open period whose snapshot horizon differs from the database clock
      that stamps `ingested_at`. A display window's default bound (control
      detail's `until`) is not a horizon.

## Test Strategy

None of these probes exist yet. Each is named so the claim reads as
machine-checkable rather than `manual`; a missing probe reports MISSING and
the claim stays open. ISC-1's probe fails on `main` today (13 copies, 31 bind
sites) and is the one that must be seen failing before it passes.

| isc   | tier    | type | check                                                                                    | threshold | tool                                                      |
| ----- | ------- | ---- | ---------------------------------------------------------------------------------------- | --------- | --------------------------------------------------------- |
| ISC-1 | pure    | bash | predicate only in allowlisted canonical fragments; no kind binding outside the module    | 0         | `bash isa/probes/evidence-visibility-guard.sh`            |
| ISC-2 | service | bash | a record amended in at revision N resolves as a citation at revision N                   | 0         | `bash isa/probes/evidence-visibility-amended-citation.sh` |
| ISC-3 | service | bash | the four frozen-period readers return one record set per control at one revision         | 0         | `bash isa/probes/evidence-visibility-period-agreement.sh` |
| ISC-4 | service | bash | no vantage horizon from `time.Now()`; open-period snapshot horizon is the database clock | 0         | `bash isa/probes/evidence-visibility-db-clock.sh`         |

ISC-1's guard follows `TestQueries_ControlEvaluationReadsHandleReplayRows`
(`internal/eval/replay_latest_state_guard_test.go`): an exact-count
allowlist, so a new copy fails and so does a removed one that the list still
names.

## Anti-claims

- A1: This epic does not make any reader see more or less evidence through
  ISC-1. Only ISC-2, ISC-3 and ISC-4 change a row set, each on its own.
- A2: It does not claim a past date is reconstructible. That is initiative
  ISC-3, which this epic makes easier to keep and does not restate.

## Not yet specified

- ISC-3's direction: whether the period's own readers follow the
  auditor-scoped set (#2470 D2) or the wider one. The rows in question arise
  only from rows with no kind, direct SQL writes and #1742 amendments of a
  routed kind, never through ingest, which bounds the blast radius but not
  the answer.

## Decisions

| Decision                                    | Bears on                                                     |
| ------------------------------------------- | ------------------------------------------------------------ |
| ADR 0012                                    | append-only ledger; visibility only reads it                 |
| ADR 0003                                    | freeze horizon pair (`observed_at`, `ingested_at`) (ISC-2/3) |
| ADR 0028 decision 9                         | the control-free rule this module owns (ISC-1)               |
| ADR 0026                                    | `tenant_id` predicate as a second leg under RLS              |
| `docs/audit-log/2924-…` D5, D6              | replay reads today's kinds; pinned reads are pre-cutover     |
| `docs/audit-log/2470-…` D2                  | auditor-scoped reads by `control_id` only (ISC-3)            |
| `docs/audit-log/3038-freeze-lock-decisions` | the database clock (ISC-4)                                   |

## Changelog

### 2026-12-21 · specified

Filed from an architecture review of the most-changed code in the previous
150 commits, then grilled to a shared design with Matt the same day. The
module, `internal/evidence/visibility`, exposes record, count and id reads
from a vantage and resolves the vantage's horizon, amended ids and kinds
itself; the three aggregate queries (portfolio, freshness, checklist) take
its resolved bindings. `routed` and `unbound` stay for ingest, which decides
routing at write time. `GLOSSARY.md` gains **Evidence visibility** and
**Vantage**, and its "the two share no SQL" wording now says what AC-5
actually holds: the live path never reads `audit_periods`.

ISC-1 lands in two pull requests, the readers first and the
`authz_attrs.go` copy second, because a regression in the second is an
access-control change rather than a wrong count. Both run the
characterization test unchanged, and the second runs the auditor authz
harness as well.
