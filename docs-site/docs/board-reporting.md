# Board reporting — monthly brief and quarterly pack

<!-- Slice 057 shipped the board-pack-preview screenshot at
     docs/images/board-pack-preview.png. Kept out of the docs-site to
     avoid duplicating ~250 KB; the canonical render is in the README
     "Screenshots" section. -->

<!-- prettier-ignore-start -->
!!! info "What you'll learn"

    - What the monthly brief and quarterly pack contain
    - How to generate each one
    - How the AI-drafted narrative is bounded by the AI-assist boundary
<!-- prettier-ignore-end -->

Board reporting is **first-class** in security-atlas — the second half
of the v1 binary success test is that the solo security leader files
their next quarterly board pack from this tool. Two artifacts ship:

| Artifact           | Cadence       | Audience                                  |
| ------------------ | ------------- | ----------------------------------------- |
| **Monthly brief**  | every month   | the CEO and the security leader's manager |
| **Quarterly pack** | every quarter | the full board                            |

## Monthly brief

A one-page status. Generates in seconds from live evidence and control
state — no manual data entry required.

Generate one from the web UI, or over the API:

```sh
# Generate the brief for a report date. Returns 201 with
# { id, period_end, generated_at, content, narrative_md }.
curl -fsS -X POST http://localhost:8080/v1/board-briefs \
  -H "Authorization: Bearer $ATLAS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"period_end":"2026-04-30"}'

# Fetch it back as Markdown or PDF.
curl -fsS http://localhost:8080/v1/board-briefs/<id>.md \
  -H "Authorization: Bearer $ATLAS_TOKEN"
curl -fsS http://localhost:8080/v1/board-briefs/<id>/pdf \
  -H "Authorization: Bearer $ATLAS_TOKEN" -o brief.pdf
```

What it contains:

- **Coverage** — % of applicable controls passing, by framework, with
  the trailing-30-day delta
- **Open findings** — count by severity, oldest age
- **Top risks** — the top 5 from the risk register (residual rank)
- **Calendar** — exceptions expiring, policy re-acks due, audit
  milestones in the next 30 days
- **Narrative** — three short paragraphs drafted from the metrics, ready
  for human edit

## Quarterly pack

A 6-12 page board-ready document. Same data, deeper cuts:

- **Coverage** — by framework, by quarter, with quarter-over-quarter
  trend
- **Investment vs coverage** — manual entry; what was spent vs what
  shifted (this is the only manually-entered section in v1)
- **Risk register** — top 10 risks, residual rank, ownership, status
- **Vendor program** — vendor count, criticality distribution, reviews
  completed
- **Policy program** — published policies, acknowledgment rates,
  pending re-acks
- **Audit posture** — open AuditPeriods, frozen periods this quarter,
  open findings, POA&M status
- **Narrative** — five auto-drafted sections, every one human-approved
  before the pack is published. A draft can be exported; it labels each
  section approved or not approved

The pack is a three-step flow — generate, approve each narrative section,
then publish — because no AI-drafted section leaves the system unapproved:

The [AI board narrative](#approving-the-ai-board-narrative) is separate from the
pack's own sections. Approve it on its page before step 1 if the pack is to
include it.

```sh
# 1. Generate the draft pack for the period end date.
curl -fsS -X POST http://localhost:8080/v1/board-packs \
  -H "Authorization: Bearer $ATLAS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"period_end":"2026-03-31"}'

# 2. Approve each narrative section in the web app, on the pack's page
#    (/board-packs/<id>), as a tenant admin. Approval takes a web sign-in;
#    an API key or CLI token is refused (#3329). The approval sends the hash
#    of the section shown (section_hashes[<key>]) and is refused with 409 if
#    the section changed since the page loaded it; review it and approve again.

# 3. Publish, then export.
curl -fsS -X POST http://localhost:8080/v1/board-packs/<id>/publish \
  -H "Authorization: Bearer $ATLAS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"published_by":"you@example.com"}'
curl -fsS http://localhost:8080/v1/board-packs/<id>/pdf \
  -H "Authorization: Bearer $ATLAS_TOKEN" -o board-pack-2026q1.pdf
```

## Approving the AI board narrative

Open **Board packs**, then **Review the AI board narrative**, and enter the
period end. A tenant admin sees each stored section and can generate, edit,
approve or reject it, one section at a time. Other people who can read board
reports see the approved sections only.

- Loading the page generates nothing.
- Approve is offered only while the text is not empty and every record it cites
  is one of that section's cited records.
- Regenerating an approved section removes its approval; the page asks first.
- Rejecting deletes an unapproved draft. The deletion is written to the audit
  log, and the generated text stays in the AI generation record. An approved
  section cannot be rejected, and neither can one that has changed since the
  page loaded it; reload and look again.

The API equivalents are `GET /v1/board/narrative?period_end=YYYY-MM-DD`,
`POST /v1/board/narrative/approve` with
`{"record_id": "...", "final_text": "...", "content_hash": "..."}`, and
`POST /v1/board/narrative/reject` with
`{"record_id": "...", "content_hash": "..."}`. Take `record_id` and
`content_hash` from the read whose text you reviewed. Both answer 409 when the
section has changed since that read. Approving takes a web sign-in, so an API
key or CLI token is refused on the approve call (#3329).

### Approved text in the board pack

Generating a board pack copies in the narrative sections approved for exactly
that period end, under **Board narrative** after the pack's own sections. The
page, the PDF and the Markdown export show the same text, labelled as an
AI-assisted draft a person approved, with the model that drafted it. Drafts and
rejected text are never included.

A pack prints no record ids: each id the text cites becomes a numbered source,
listed under the section with the control's or evidence item's name as it was
when the pack was generated. Each section also shows the date of its figures: the
day it was approved if the approver changed the text, else the day it was
drafted. They can differ from the pack's own.

- Approve the narrative **before** you generate the pack. A pack does not pick
  up text approved or changed later; generate a new one.
- If a section a draft pack holds is regenerated, or approved again with
  different text, the draft page names it and publishing answers 409. Generate
  a new pack; edits to the old draft's sections are not carried over. Until you
  do, the old draft and its exports, which are labelled as a draft, still show
  the earlier text.
- A published pack never changes.
- With the risk module switched off, the risk posture narrative is left out,
  as the top risks section is.

### What an approval records

Each approval, including a repeat approval of the same section, adds one entry
with the action `board_narrative.approve`, saved together with the approval.
It holds:

- who approved and when;
- the section and period;
- the model name and version, and the prompt version;
- whether the approved text differs from the AI draft;
- the difference: the draft lines that were removed (`- `) and the approved
  lines that were added (`+ `). The comparison is always with the AI draft,
  not with an earlier approval.

The difference is kept up to 16 KiB of text. Past that it is cut and the entry
is marked `difference_truncated`. The whole approved text stays on the section
until it is replaced, and the whole draft stays in the AI generation record.

Who sees what:

| Reader                         | That it was approved, by whom, when | Section, period, model, prompt version, changed or not | The difference |
| ------------------------------ | ----------------------------------- | ------------------------------------------------------ | -------------- |
| Tenant admin                   | Yes                                 | Yes                                                    | Yes            |
| GRC engineer                   | Yes                                 | Yes                                                    | No             |
| Auditor, control owner, viewer | Yes                                 | No                                                     | No             |

Everyone finds the entry in **Activity**. Admins and GRC engineers also find it
in the unified audit log and its export, and tenant admins in
`GET /v1/admin/audit-log`. Approvals made before this was recorded have no
entry.

## How the AI-drafted narrative is bounded

This is the most valuable feature for solo operators **and** the highest
risk feature if it hallucinates. security-atlas's
[AI-assist boundary](https://github.com/mgoodric/security-atlas/blob/main/CLAUDE.md#ai-assist-boundary-hard)
constrains it strictly:

- The narrative is **drafted**, never published. Every section requires
  one-click human approval before the pack is published. Draft packs export
  too, with each section labelled.
- An approval covers the content that was shown. Editing an approved section
  withdraws its approval, and an approval of content that has since changed
  is refused (409).
- The draft cites the metrics it relied on. A reader can click any
  number and see the underlying evidence record.
- Every approval writes one audit log entry. See
  [What an approval records](#what-an-approval-records).
- The default inference backend is **local Ollama** (no data leaves the
  deployment). Cloud LLMs (Anthropic / OpenAI / Bedrock) are opt-in
  per-tenant, with a visible banner in the UI when the tenant is routed
  there.
- AI **never** fabricates control coverage that has no evidence
  backing. If coverage for a framework is 73%, the narrative says 73%.

Schema-level enforcement: a section with `ai_assisted=true` cannot have
`human_approved=true` without `human_approver` set. The constraint is in
the database, not the application.

## What is deliberately deferred

- Per-section style memory across packs (e.g., "always lead with
  vendor risk")
- Per-tenant brand kit beyond a logo and a colour
- Live-link board packs (the export is a deterministic, signed PDF;
  a portal is phase 3, not v1)

## Next steps

- [Intro →](index.md) — back to the top
- For a deeper architectural read: [`Plans/canvas/07-metrics.md`](https://github.com/mgoodric/security-atlas/blob/main/Plans/canvas/07-metrics.md)

---

## Was this helpful?

Tell us in [GitHub Discussions](https://github.com/mgoodric/security-atlas/discussions).
