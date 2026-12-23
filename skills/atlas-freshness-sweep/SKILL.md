---
name: atlas-freshness-sweep
description: Find security-atlas controls whose evidence is stale or missing, so the team can refresh it before an audit. Read-only. USE WHEN stale evidence, evidence freshness, which controls are stale, evidence gaps, controls without evidence, freshness sweep, what needs refreshing, evidence coverage check.
---

# /atlas-freshness-sweep — controls with stale or missing evidence

Surface the controls whose supporting evidence is stale or absent, so the operator
can refresh it before it bites them in an audit. **Read-only.**

## Prerequisite

The [atlas-mcp server](../../docs-site/docs/mcp.md) must be connected with the
`list_controls` and `get_control` tools available.

## Steps

1. Call `list_controls` with `freshness: "stale"`, then with
   `freshness: "no_evidence"`. The platform's freshness verdict is the one to
   report; do not recompute it from timestamps. If a result has `capped: true`,
   page with `offset`.
2. For the oldest few stale controls, call `get_control` to see which evidence
   kind is missing and when the newest record was observed.
3. A never-evaluated control has `state: null` and matches neither filter. Call
   `list_controls` with no filter and list those separately.
4. Report, worst first:
   - Controls with **no evidence** (highest priority — an auditor sees an
     unsupported control).
   - Controls with **stale evidence**, sorted oldest-first by
     `last_observed_at`, with the owner.

## Output shape

```
Freshness sweep — <tenant>, <date>

No evidence (<count>):
- <control> (<family>, owner <name or unassigned>)
...

Stale evidence (<count>):
- <control> — last seen <date> (<age> ago), owner <name>
...

Never evaluated: <count>
Fresh: <count> controls.
```

## Boundaries

- Read-only. Do NOT push evidence or change control state here. If the operator
  wants to record fresh evidence, hand off to `push_evidence` — which files a
  proposal for their approval in the web app, not an unattended write. You cannot
  approve it, and must not ask for their browser session or password.
- Freshness follows each control's own freshness class. If the operator wants a
  different threshold, say you are applying theirs to `last_observed_at`.
- Report only what the tools return; do not assume a control is covered because it
  "should" be.
