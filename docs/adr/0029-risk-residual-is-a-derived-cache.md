# ADR 0029: A Risk's Residual Is a Derived Cache, Re-derived From a Database Queue

**Status:** Accepted

**Date:** 2026-12-21

**Decides:** whether a risk keeps a stored residual, what may write it, what triggers re-deriving it, and how fresh it is.

**Claims:** `isa/risk-residual.md`. Decisions settled in Matt's grill of 2026-12-21; facts read at `origin/main` `a53aa8e0`.

---

## Context

Slice 020 made a risk's residual a function of its inherent score and the effectiveness of its linked controls. Its issue carried a P0 anti-criterion: the platform "does NOT cache residual scores beyond their staleness threshold (must reflect current effectiveness)" (`docs/issues/020-risk-control-linkage-residual.md:36`). Its decisions log persisted only human inputs and derived the rest at read time (`docs/audit-log/020-risk-control-linkage-residual-decisions.md:119-124`). The code nonetheless stores the derived value on `risks.residual_score`, so that readers "can read it without recomputing" (`internal/risk/residual_store.go:345-347`). No ADR chose that.

As of `a53aa8e0` the stored value is written by three paths only: PATCH of an inherent score or methodology, link and unlink, and the NATS subscriber on `evidence.ingest`. The only publisher on that subject is the HTTP evidence push. Everything else that changes a residual input leaves the stored value stale:

- API create, risk-import approval, MCP `create_risk` and aggregation parents. They store `{}`, a caller-supplied value or a sheet's value.
- Exception activation, revocation and expiry, attestation, "Evaluate now", the hourly sweep, gRPC and MCP evidence, and every domain writer that calls the ingest pipeline directly.
- The clock. Operational effectiveness is a 30-day window ending now, so the derived value moves with no write at all.

A risk with a 5×5 score and no linked controls stays `{}` permanently, because no event ever selects it. The web list, the web detail page, the board brief, exports and MCP `list_risks` all read the stored value. Only `GET /v1/risks/{id}`'s `residual` block and MCP `get_risk` derive live.

## Options

1. **Derive on every read; store nothing.** This meets the P0 by construction. Deriving costs about 3 + 6N statements per risk, where N is the number of linked controls, and no batched form exists. A list page holds up to 500 risks and an export up to 50,000. It needs a batched deriver before it can ship.
2. **Keep the stored value, add a `residual_derived_at` stamp, and show its age.** This is honest about staleness and fixes none of it.
3. **Keep the stored value as a cache, and re-derive it whenever any input changes, from a queue the database fills.**

## Decision

Option 3.

1. **The stored residual is a cache of `Derive`, never an input.**
   - **No caller writes it.** API create refuses `residual_score` with a 400 naming the field, as PATCH already does. Risk import accepts the column so a register round-trips, ignores it, and notes per row that the residual is derived from linked controls.
   - **What is stored is exactly what `Derive` returns.** That includes the result for a risk with no linked controls (the inherent score with a `no_controls_linked` warning) and for FAIR. An unscored risk is stored as `{}`, as `docs/audit-log/2867-unscored-residual-decisions.md` D3 already decided.
   - **This supersedes `docs/audit-log/3005-nats-subscriber-deterministic-errors-decisions.md` D4,** which kept a written residual on a risk without links.
2. **The database enqueues; one worker drains.**
   - **Enqueue triggers.** `AFTER INSERT ON control_evaluations` enqueues every risk linked to the evaluated control. Triggers on a change to a risk's inherent score or methodology, and on inserts into and deletes from its control links, enqueue that risk.
   - **Queue rows.** The queue holds one row per (tenant, risk) and absorbs repeats with `ON CONFLICT DO NOTHING`. It is tenant-scoped under RLS like every such table.
   - **The worker.** It runs in `cmd/atlas`, wakes on `LISTEN/NOTIFY` with a 30-second poll as a fallback, and claims rows with `SKIP LOCKED`. It re-derives each claimed risk through `Derive` under that row's tenant context.
   - **Why the database.** It is the one place every writer passes through, including writers that do not exist yet. An in-process hook or a message per change would each have to be remembered at every writer, and forgetting it is the bug this ADR exists to end.
3. **Failures are stored, not hidden.**
   - **An underivable residual** (a malformed inherent score, or an unevaluable control) is dequeued and stored as an explicit marker, which readers show as "Cannot derive".
   - **A transient failure** stays queued, with an attempt count, the last error and a backoff.
   - **A stale number is never left standing** in place of either.
4. **Freshness is named.**
   - **After a write:** its residual is stored within 60 seconds under normal load.
   - **After clock drift:** the hourly sweep writes an evaluation for every evaluated control, which re-enqueues every linked risk, so drift from the clock alone is bounded at one hour.
   - **In API responses:** create, PATCH, link and unlink return the live-derived residual, so the writer sees the current value before the cache catches up.
5. **What this retires.**
   - **The NATS residual subscriber** (`internal/risk/residual_sub.go`) and its `recompute=true` mode. Evidence now reaches the residual as an evaluation insert.
   - **The inline derive in link and unlink,** which could return a 500 for a link that had already committed.
   - **Today's stale rows,** healed by a migration that enqueues every existing risk once.

## Consequences

- The P0 anti-criterion holds with a stated bound in place of "current": a write is reflected within 60 seconds, and the clock within an hour. The bound is in this ADR and in `GLOSSARY.md` **Residual**, not implied.
- Every reader of the stored value, the board brief included, sees one shape, so the board's fallback to the inherent score whenever the residual is 0 stops covering for missing values.
- The hourly sweep now costs a residual re-derive per linked risk per hour. The work is batched and absorbs repeats, but it is real, and it scales with links, not with risks.
- A residual as of a past date is still not recorded. The board brief freezes the value it read into its own content and nothing else keeps history. That is out of scope here, and listed under "Not yet specified" in the epic.
- Readers gain a third residual state, underivable, beside scored and pending.

## References

- `isa/risk-residual.md`: the claims this decision is the design behind
- `docs/issues/020-risk-control-linkage-residual.md`: the P0 anti-criterion
- `docs/audit-log/020-risk-control-linkage-residual-decisions.md`
- `docs/audit-log/2867-unscored-residual-decisions.md` D3
- `docs/audit-log/3005-nats-subscriber-deterministic-errors-decisions.md` D4 (superseded)
