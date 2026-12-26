---
phase: specified
progress: 0
---

# Control state as of a vantage

Epic ISA. Inherits the Constraints in `isa/ISA.md` and cannot violate them.
Depends on `isa/evidence-visibility.md` (security-atlas#3207), which defines
the **Vantage** this epic reads from.

## Problem

`control_evaluations` holds live rows and **replay rows** side by side
(`GLOSSARY.md`, **Replay row**). Which row is "the" state of a control is
decided separately at every read, under three rules:

- **Live only, latest by `evaluated_at`:** 21 sites across 9 query files, one
  raw query in `internal/metrics/eval/program_effectiveness.go` and the SQL
  function `action_plan_linked_controls_pass`. Every dashboard, posture,
  board, calendar, anchor and metrics read, and `GET /v1/controls/{id}/state`
  with or without `as-of`.
- **Replay rows ranked by the instant they judged:** the two OSCAL queries
  behind the POA&M and the assessment results (#3071 D4).
- **No rule:** the History tab, which shows a replay row as a run judged at the
  moment the replay ran (#3071 D3 left this for a follow-up).

The rules are deliberate (`docs/audit-log/3071-replay-latest-state-decisions.md`),
but nothing states which one a new read should use, and the guard that
watches them (`internal/eval/replay_latest_state_guard_test.go`) checks only
that the token `evaluated_as_of` appears near each read. Either rule, or the
column named in a select list, passes it. It does not scan SQL functions in
`migrations/` or Go under `cmd/`.

The cost is latent. A live fail at t0 and a replay written before a period's
`frozen_at` judging an instant after t0 as pass make
`GET /v1/controls/{id}/state?as-of=frozen_at` report fail while the period's
POA&M reports no finding. No production path writes a replay row today
(`Engine.Replay` has no caller outside tests; every evaluation passes the live
instant), so no shipped surface disagrees yet. The first production replay
writer makes all of them disagree at once.

"Which exceptions are in force at T" has the same shape at smaller scale. Live
evaluation reads `status='active'` and then the window, replay reads the
lifecycle stamps and then the window, and the OSCAL export has a third copy
(`internal/oscal/excepted.go` `inForceAt`). They agree on every case checked,
under the lifecycle CHECKs from #3070, but nothing makes them agree. The
board's "active in the register" (#3057 D2) is a different question and stays
different.

## Vision

A reader names a control and a vantage and gets its state. A **Live** vantage
never sees a replay row; an **Instant** or **Period** vantage sees the best
judgment of its instant, replay or live. Which rule applies follows from the
vantage, never from the reader. An exception's effect is decided by one
definition of **in force**.

## Out of Scope

- Writing replay rows in production. This epic makes every reader correct for
  the day one exists; it does not ship the writer.
- The board's **active in the register** (#3057 D2). Named in `GLOSSARY.md` so
  it is not reconciled with **in force** by mistake.
- Which evidence a control sees. That is `isa/evidence-visibility.md`.
- The audit-period control-state endpoint
  (`GET /v1/audit-periods/{id}/control-state`), which reads evidence, not
  `control_evaluations`. Its evidence set is `isa/evidence-visibility.md`
  ISC-3.

## Constraints

- **Consolidation changes no reader's result.** A characterization test pins,
  over one fixture of interleaved live and replay rows, the rows every current
  reader of `control_evaluations` returns, and over one fixture of exception
  lifecycles, the in-force set each of the three in-force readers returns. The
  exception fixture includes a NULL `effective_from`, a window that expired
  before the sweep ran, a future `effective_from`, a revocation, and a row
  marked `expired` whose `expires_at` is still in the future (no CHECK rules
  it out). It lands green on `main` before any reader moves, and ISC-1 lands
  with it unchanged.
- **A replay row is never current state** (#3071 D2). No claim here may make a
  **Live** read return one.
- **Live wins a tie** (#3071 D4). Where a replay row and a live row judge the
  same instant, the live row is the state.
- **The board keeps its own question.** No claim changes
  `BoardBriefExceptionAggregate`'s membership.

## Goal

Every read of a control's state follows the rule its vantage implies, a test
fails on any read that picks a rule of its own, and the three readers of
exceptions in force share one definition.

## Claims

Order: ISC-1 first. ISC-2 and ISC-3 after it, in either order. ISC-4 last.

### S1 · One rule per vantage

- [ ] ISC-1: Every read of a control's state uses the rule its vantage
      implies, decided in one place. Falsifier: a read of
      `control_evaluations` in `internal/db/queries/`, a SQL function under
      `migrations/sql/`, or non-test Go under `internal/` or `cmd/`, that
      contains neither canonical fragment (live, or as-of) byte-identical and
      is not an allowlisted cell scan that never picks a state.

### S2 · Reads about the past agree with the assessment results

- [ ] ISC-2: Every as-of read of a control's state agrees with the OSCAL
      assessment results for the same instant. The as-of reads are
      `GET /v1/controls/{id}/state?as-of=`, board-pack findings at
      `period_end`, drift's passing controls for a day, and the posture trend
      points. Falsifier: a fixture with a live run and a later-written replay
      row of an earlier instant, on which any of those reads, at an instant the
      replay judged, reports a different state for a cell than the assessment
      results built for the same instant.

### S3 · Replay rows are labelled

- [ ] ISC-3: A replay row in a control's evaluation history is shown as a
      replay of the instant it judged. Falsifier: a history response that
      omits a replay row's `evaluated_as_of`, or a History tab that renders a
      replay row with no indication that it is a replay, or under the instant
      it ran rather than the one it judged.

### S4 · One definition of in force

- [ ] ISC-4: Live evaluation, replay evaluation and the OSCAL assessment
      results decide whether an exception is in force at an instant by one
      definition. Falsifier: one exception fixture and one instant on which any
      two of the three return a different in-force set, or a fourth
      implementation of the in-force rule outside that definition (the board's
      **active in the register** is not one).

## Test Strategy

None of these probes exist yet. Each is named so the claim reads as
machine-checkable rather than `manual`; a missing probe reports MISSING and
the claim stays open. ISC-1's probe fails on `main` today: the reads hold the
token, not a canonical fragment. ISC-2's and ISC-3's probes write replay rows
through the test harness, so they fail today even though production does not
write one.

| isc   | tier    | type | check                                                                                   | threshold | tool                                                  |
| ----- | ------- | ---- | --------------------------------------------------------------------------------------- | --------- | ----------------------------------------------------- |
| ISC-1 | pure    | bash | every `control_evaluations` read holds one canonical fragment or is an allowlisted scan | 0         | `bash isa/probes/control-state-rule-guard.sh`         |
| ISC-2 | service | bash | the four as-of reads equal the assessment results at a replayed instant                 | 0         | `bash isa/probes/control-state-as-of-agrees.sh`       |
| ISC-3 | service | bash | a replay row's history entry carries and renders the instant it judged                  | 0         | `bash isa/probes/control-state-history-replay.sh`     |
| ISC-4 | service | bash | the three in-force readers return one set per fixture instant                           | 0         | `bash isa/probes/control-state-exception-in-force.sh` |

ISC-1's guard replaces the token check in
`internal/eval/replay_latest_state_guard_test.go`, keeping its exact-count
allowlist, so a new read with no fragment fails and so does an allowlist entry
for a read that no longer exists.

## Anti-claims

- A1: This epic does not make any surface show replay-derived state today. No
  production path writes a replay row; the claims hold the readers ready for
  the first one.
- A2: It does not reconcile the board's **active in the register** with
  **in force**. They answer different questions, on purpose.

## Not yet specified

- Whether a CHECK should rule out an exception marked `expired` whose
  `expires_at` is still in the future
  (`status <> 'expired' OR expires_at <= expired_at`). The only transition to
  `expired` is the daily sweep, which runs after `expires_at`; whether any
  other path, backfill or hand repair writes one is unchecked. Decided when
  ISC-4 is worked; the characterization fixture holds the case either way.
- Which surface ships the first production replay writer. Not this epic.

## Decisions

| Decision                                                                  | Bears on                                                       |
| ------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `docs/audit-log/3071-replay-latest-state-decisions.md` D1-D4              | the live and as-of rules; replay rows in the AR (ISC-1, ISC-2) |
| `docs/audit-log/3037-replay-exceptions-as-of-decisions.md` D1, D2         | replay reads exceptions from lifecycle stamps (ISC-4)          |
| `docs/audit-log/3057-board-exception-aggregate-as-of-decisions.md` D1, D2 | the board's active-in-the-register predicate (out of scope)    |
| ADR 0012                                                                  | append-only ledgers; evaluation rows are never rewritten       |
| `isa/evidence-visibility.md`                                              | the **Vantage** this epic reads from                           |

## Changelog

### 2026-12-21 · specified

Filed from the same architecture review as `isa/evidence-visibility.md`
(candidates "control state as of T" and "exception in force at T"), grilled
with Matt the same day. The inventory changed the shape: every disagreement
needs a replay row, and no production path writes one, so the epic is narrow
and its probes write replay rows through the test harness. The read rule
follows the vantage (live reads exclude replay rows, as-of and period reads
rank them by the instant they judged), which is the line #3071 drew, extended
from the assessment results to every as-of read. `GLOSSARY.md` gains
**Replay row**, **In force at T** and **Active in the register at T**, and
two stale lines are corrected: the latest row by `evaluated_at` is the live
state only, and the engine honours exceptions in force rather than reading
`active` rows.
