---
phase: specified
progress: 0
---

# Risk residual

Epic ISA. Inherits the Constraints in `isa/ISA.md` and cannot violate them.
The design behind these claims is ADR 0029.

## Problem

A risk's residual (`GLOSSARY.md`, **Residual**) is derived from its inherent
score and the effectiveness of its linked controls, and stored on the risk
row. Only three paths ever store a derived value: PATCH of the inherent score
or methodology, link and unlink, and a subscriber on HTTP evidence pushes.
Every other change to an input leaves the stored value wrong:

- A risk created through the API, approved from an import, created over MCP
  or generated as an aggregation parent stores `{}`, a caller's number or a
  sheet's number, and keeps it until one of the three paths happens to touch
  it. A 5×5 risk with no linked controls keeps it forever.
- Exception activation, revocation and expiry, attestation, "Evaluate now",
  the hourly sweep, gRPC and MCP evidence and every domain writer change a
  linked control's effectiveness without reaching the subscriber.
- Effectiveness is a 30-day window ending now, so the derived value moves
  with the clock alone.

The web register, the risk detail page, the board brief, exports and MCP
`list_risks` all read the stored value. The only live readers are
`GET /v1/risks/{id}`'s `residual` block and MCP `get_risk`. Slice 020 made it
a P0 anti-criterion that a residual is never cached beyond its staleness
threshold; nothing enforces one.

One reader is wrong in a different way: the `open_risk_financial_exposure`
metric reads `likelihood` and `impact` from the stored residual, which a
derived residual never carries, so the metric counts only hand-entered and
demo residuals.

## Vision

The stored residual is a cache of what the risk derives, refreshed by the
database whenever an input changes, within a stated bound. Nobody writes it
by hand, nothing reads a shape it does not have, and a residual that cannot
be derived says so instead of showing an old number.

## Out of Scope

- A residual as of a past date. Nothing records residual history; the board
  brief freezes the value it read into its own content. Listed under Not yet
  specified.
- An audit row for each residual change.
- A human-assessed residual kept beside the derived one. Revisit only if
  users ask to record their own assessment.
- How effectiveness itself is computed (slice 020's formula, the 30-day
  window).

## Constraints

- **Stored equals derived, with no special cases.** What is stored is exactly
  what `Derive` returns, including a risk with no linked controls and a FAIR
  risk. An unscored risk is stored as `{}` (`docs/audit-log/2867-unscored-residual-decisions.md` D3).
  `docs/audit-log/3005-nats-subscriber-deterministic-errors-decisions.md` D4, which kept a written residual on a risk without
  links, is superseded (ADR 0029).
- **The database decides when to re-derive.** Inputs enqueue the risk by
  trigger in the transaction that changed them; no writer calls a re-derive
  itself. A writer that forgets is the failure this epic exists to end, so
  the mechanism cannot depend on remembering.
- **A failure is stored, never hidden.** An underivable residual is stored as
  an explicit marker; a transient failure stays queued. A stale number never
  stands in for either.
- **The drain crosses tenants the way the hourly sweep does:** it sets each
  row's tenant context (`tenancy.WithTenant`, as in
  `internal/eval/consumer.go` ~:145) before it reads or writes, so RLS binds
  every derive. It never reads a risk outside its row's tenant.
- **The writer sees the current value.** Create, PATCH, link and unlink return
  the live-derived residual in their response.

## Goal

Every surface that shows a risk's residual shows the value its inputs derive,
or an explicit "cannot derive", no more than 60 seconds after the last write
and no more than an hour after the clock moved it.

## Claims

Order: ISC-1 first. ISC-2 and ISC-4 after it. ISC-3 is independent.

### R1 · The cache is never stale past its bound

- [ ] ISC-1: After any write that changes a residual input, once the queue has
      drained, the stored residual equals what the risk derives. Falsifier: a
      write through any path in the inventory below, followed by a drained
      queue, after which a risk's stored residual differs from `Derive` for
      that risk at that instant. Paths: API create (with and without linked
      controls), risk-import approval, MCP `create_risk`, aggregation-parent
      creation and inherent update, PATCH of inherent score and methodology,
      link and unlink, control deletion, exception activation, revocation and
      expiry, attestation, "Evaluate now", the hourly sweep, HTTP, gRPC and
      MCP evidence, and a domain writer.
- [ ] ISC-2: A write's residual is stored within 60 seconds. Falsifier: under
      normal load, a write that changes a residual input whose stored residual
      does not equal `Derive` 60 seconds later.

### R2 · Only the platform writes a residual

- [ ] ISC-3: No caller can write a residual. Falsifier: an API create that
      accepts `residual_score`, or a risk-import approval whose stored residual
      came from the sheet's residual column rather than from `Derive`, or an
      import that drops that column without a per-row note.

### R3 · Readers read the shape that is stored

- [ ] ISC-4: Every reader of the stored residual reads the derived shape.
      Falsifier: a reader of `risks.residual_score` that reads a key a derived
      residual never carries; today `open_risk_financial_exposure`, which
      reads `likelihood` and `impact` and so counts no derived residual.

## Test Strategy

None of these probes exist yet. Each is named so the claim reads as
machine-checkable rather than `manual`; a missing probe reports MISSING and
the claim stays open. ISC-1's probe fails on `main` today on its first path:
an API create with linked controls stores `{}`.

| isc   | tier    | type | check                                                                   | threshold | tool                                                     |
| ----- | ------- | ---- | ----------------------------------------------------------------------- | --------- | -------------------------------------------------------- |
| ISC-1 | service | bash | every write path, then a drained queue: stored residual equals `Derive` | 0         | `bash isa/probes/risk-residual-stored-equals-derived.sh` |
| ISC-2 | service | bash | stored residual equals `Derive` 60 s after a write                      | 0         | `bash isa/probes/risk-residual-freshness.sh`             |
| ISC-3 | service | bash | create refuses `residual_score`; import ignores the column with a note  | 0         | `bash isa/probes/risk-residual-no-caller-writes.sh`      |
| ISC-4 | service | bash | a seeded derived residual is counted by `open_risk_financial_exposure`  | 0         | `bash isa/probes/risk-residual-reader-shape.sh`          |

## Anti-claims

- A1: This epic does not make the residual current to the second. It makes it
  current to a stated bound: 60 seconds after a write, an hour after the
  clock.
- A2: It does not change how a residual is computed. The formula, weights and
  window are slice 020's.

## Not yet specified

- Residual history: whether a residual as of a past date should be
  recoverable, for the board brief and for a risk's own history. Nothing
  records it today, and this epic does not start to.

## Decisions

| Decision                                                                   | Bears on                                                          |
| -------------------------------------------------------------------------- | ----------------------------------------------------------------- |
| ADR 0029                                                                   | the derived cache, the database queue, freshness (all)            |
| ADR 0011                                                                   | the queue table is tenant-scoped under RLS                        |
| `docs/issues/020-risk-control-linkage-residual.md` P0                      | "does NOT cache residual scores beyond their staleness threshold" |
| `docs/audit-log/2867-unscored-residual-decisions.md` D3                    | an unscored residual is stored as `{}` (ISC-1)                    |
| `docs/audit-log/3005-nats-subscriber-deterministic-errors-decisions.md` D4 | superseded by ADR 0029 (ISC-1)                                    |

## Changelog

### 2026-12-21 · specified

Filed from the same architecture review as `isa/evidence-visibility.md` and
`isa/control-state.md` (candidate "residual re-derivation belongs to the risk
write module"), grilled with Matt the same day. The inventory widened it:
the review had seen create, import and MCP skip the re-derive, and the
inventory found that every control-state change outside HTTP evidence
pushes, and the clock itself, do too, and that the web detail page reads the
stored value as well. The fix moved from "the risk write module re-derives"
to "the database enqueues and one worker drains", because a mechanism every
writer must remember is the one that failed. ADR 0029 records the trade-off;
`GLOSSARY.md` gains **Residual**.
