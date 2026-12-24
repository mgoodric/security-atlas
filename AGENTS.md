# AGENTS.md — security-atlas

> Read this first when starting any session in this repo.
>
> **This file is the canonical per-repo agent context** (open-engine
> `docs/AGENTS-MD-CONVENTION.md`, OE-642). `CLAUDE.md` at the repo root is a
> symlink to it — Claude Code reads it via the symlink; Codex and agy read
> `AGENTS.md` natively. Edit `AGENTS.md` only; never create diverging content
> in a harness-specific file. Engine autonomy policy (risk tiers, escalation)
> lives in open-engine `docs/AUTONOMY.md` and is referenced, not restated,
> here.

**Status:** v1 backlog fully merged on `main`; v2 work in progress.

Two systems of record, and they answer different questions:

| Question                        | Where it is answered                                                                               |
| ------------------------------- | -------------------------------------------------------------------------------------------------- |
| What is true when this is done? | `isa/` — `isa/ISA.md` (initiative) and `isa/<epic>.md`. Claims with falsifiers and probes.         |
| Why is it shaped this way?      | `Plans/` (the canvas) for design intent, `docs/adr/` for the trade-off behind a ratified decision. |
| What actually shipped?          | `main` and its history.                                                                            |

**The slice workflow is retired.** `docs/issues/NNN-*.md`, `docs/issues/_STATUS.md`,
`docs/issues/_INDEX.md`, `docs/issues/_events.jsonl`, `Plans/prompts/*` and the
`chore(status)` commit trail are **history, not process** — accurate records of how
the 69 v1 slices and their v2 follow-ons were built, and no longer how work is
filed or tracked. Do not add a slice doc, do not edit `_STATUS.md`, do not append
to `_events.jsonl`. Plane / Open Engine (`OE-NNN` in older commit subjects) is
retired for the same reason. New work is stated as a claim in `isa/`.

---

## What this project is

`security-atlas` is an open-source, self-hostable, replacement-grade GRC platform — a control-graph and evidence-pipeline system that lets a security program run against many frameworks (SOC 2, ISO 27001, NIST CSF, PCI DSS, HIPAA, GDPR) from one source of truth. Spine: the [Secure Controls Framework](https://securecontrolsframework.com/) (~1,400 controls crosswalked to 200+ frameworks via NIST IR 8477 STRM). Wire format: NIST OSCAL.

**Primary user (v1):** the solo security leader at a 50–150-person security-product startup who runs the entire program — risk register, board reporting, SOC 2, vendor reviews, policies, exceptions — alone, and whose customers will diligence the diligence tool itself.

**v1 success test (binary):** does that user run their next SOC 2 audit out of security-atlas, generate the next board pack from it, and not reach for Vanta or a Google Sheet to fill a gap? If yes, v1 is done.

---

## Build / test / lint

`just` (justfile at root) is the task runner; `just` alone lists every recipe.
The full table is in `CONTRIBUTING.md` "Task surface". The load-bearing ones:

```bash
# build:
just build              # build-go (go build ./...) + build-frontend (npm workspaces)

# test (unit tiers — no external services needed):
just test               # test-go (go test ./...) + test-frontend (vitest in web/)

# integration (real Postgres w/ RLS — see harness below):
just db-up              # local postgres:16-alpine in Docker (container: security-atlas-pg)
just migrate-up         # bootstrap roles + apply migrations/sql/*.sql (needs $DATABASE_URL)
just test-integration   # go test -tags=integration on ./internal/db/..., or on the packages given; fails without $DATABASE_URL and $DATABASE_URL_APP

# lint / typecheck:
just lint               # lint-go (golangci-lint, pinned) + errleak + duphelper + frontend + python

# everything CI-shaped locally:
just ci                 # lint + test + build
```

### Toolchain pins

Local and CI read the same pin files, so they cannot drift:

| Tool | Pinned in                                     | CI reads it via                                        |
| ---- | --------------------------------------------- | ------------------------------------------------------ |
| Node | `.nvmrc` (root; `web/` inherits it)           | `actions/setup-node` `node-version-file: .nvmrc`       |
| uv   | `pyproject.toml` `[tool.uv] required-version` | `astral-sh/setup-uv` (reads the root `pyproject.toml`) |

Run `nvm use` at the repo root (or anywhere below it — nvm searches upward)
before any `npm`/`node` command. To change a version, edit the pin file only;
never re-add a literal `node-version:` or setup-uv `version:` to a workflow.

### The integration harness (not a mocked DB)

Integration tests run against a **real Postgres with RLS enforced** — never a
mock. Two connection roles matter:

- `$DATABASE_URL` — the migrate/owner role (`atlas_migrate`); used by
  `just migrate-up`.
- `$DATABASE_URL_APP` — the **non-owner app role** that RLS actually binds on;
  used by the tests. Tests skip (with a stderr note) when it is unset, so a
  green run without `$DATABASE_URL_APP` proves nothing.

Local `just test-integration` covers `./internal/db/...` unless given packages
(`just test-integration ./internal/api/...`), and fails when either URL is
unset rather than skipping. CI runs the wider
suite — `go test -count=1 -tags=integration -p 1 ./internal/...` with real Postgres +
NATS + MinIO — sharded across runner legs per `scripts/integration-shards.txt`
(slice 417; guard: `just check-integration-shard-coverage`). Green local
integration is necessary, not sufficient; the CI check `Go · integration
(Postgres RLS)` is the gate.

**Concurrent sessions: use `just scratch-pg-up`, not a hand-rolled cluster.**
`just db-up` binds the fixed port 5432, so two worktrees cannot both use it.
`scripts/scratch-pg.sh` (`just scratch-pg-up` / `scratch-pg-down`) gives each
worktree its own cluster on a free port, migrates it, and prints the two URLs
(`eval "$(scripts/scratch-pg.sh env)"`). It fails closed: a failed `initdb` or
`pg_ctl start` exits before any SQL, and every destructive statement first
checks the server's `data_directory` is its own. Ad-hoc scripts on a fixed
port dropped another job's database twice (security-atlas#2033). Never drop or
create on a cluster you did not start.

---

## Read the canvas (reading order)

The full design lives in `Plans/`. On a new session:

1. **Hub:** `Plans/ARCHITECTURE_CANVAS.md` — executive summary + three load-bearing decisions + navigation
2. **Canvas sections** in order:
   - `Plans/canvas/01-vision.md` — positioning, personas, non-goals, anti-patterns
   - `Plans/canvas/02-primitives.md` — Control, Risk, Evidence, Scope, Framework, Policy
   - `Plans/canvas/03-ucf.md` — Unified Control Framework graph
   - `Plans/canvas/04-evidence-engine.md` — Evidence SDK, connectors, control-as-code, questionnaires
   - `Plans/canvas/05-scopes.md` — multidimensional scope + **FrameworkScope intersection**
   - `Plans/canvas/06-risk.md` — risk register linkage
   - `Plans/canvas/07-metrics.md` — KPIs + **board reporting first-class**
   - `Plans/canvas/08-audit-workflow.md` — auditor role, OSCAL export, **audit-period freezing**
   - `Plans/canvas/09-tech-stack.md` — architectural commitments
   - `Plans/canvas/10-roadmap.md` — MVP through phase 3
   - `Plans/canvas/11-open-questions.md` — deferred decisions
3. **Companion deep-dives:**
   - `Plans/UCF_GRAPH_MODEL.md` — graph diagrams + worked example
   - `Plans/EVIDENCE_SDK.md` — full SDK contract including push profile
4. **Mockups (archived):** `Plans/_archive/mockups/index.html` — iteration-1 UI mockups (HTML + Tailwind via CDN, no build). Archived out of the active tree (slice 437); `web/` is canonical. Per-page mockup-vs-`web/` divergence is expected and is NOT fileable drift — see `Plans/_archive/mockups/README.md`.

For a specific design question, skip the linear read and jump to the relevant section.

---

## Constitutional principles (non-negotiable)

These are the design commitments that bound every decision. Do not propose features that violate them. If a request implies a violation, surface the conflict before acting.

### Architecture invariants

1. **One control, N framework satisfactions.** The UCF is a graph with STRM-typed edges through SCF anchors. Never duplicate controls per framework. (canvas §3, `UCF_GRAPH_MODEL.md`)
2. **Ingestion and evaluation are separated stages** with an append-only evidence ledger between them. Evaluation never writes to source-of-truth evidence. Bugs in evaluation never corrupt the record. Point-in-time replay is always possible. (canvas §4.3)
3. **The Evidence SDK exposes one canonical inbound API (`IngestEvidence`)** — a single `EvidenceIngestService.Push(record) → Receipt` gRPC RPC. Connectors are first-class peers in the operator's mental model: each is a separate process that holds source-side credentials and emits to the platform via `Push`. The connector's `profiles_supported` registration metadata (`pull`, `subscribe`, `push`) describes how the connector retrieves data **from the source** (scheduled poll, event subscription, or webhook receipt); the **platform-side wire surface is always push**. (canvas §4.1, `EVIDENCE_SDK.md`)
4. **Scope is multidimensional**, not a tree. Scope cells = tuples over (BU × env × geo × cloud × data_class × product). Controls have `applicability_expr`. (canvas §5.1–5.4)
5. **FrameworkScope intersects with control applicability.** PCI CDE ≠ HIPAA covered systems ≠ SOC 2 system. `effective_scope(control, framework) = applicability_expr ∩ framework_scope.predicate`. (canvas §5.5)
6. **Tenant isolation is enforced at the database layer** via PostgreSQL Row-Level Security on every tenant-scoped table. Not application code. RLS denies on missing context. An explicit `tenant_id` predicate in a query is a permitted second leg; it never substitutes for RLS. (canvas §5.4, ADR 0026)
7. **SCF is the canonical control catalog.** Mappings go requirement → SCF anchor, never requirement → requirement directly. (canvas §3.5)
8. **OSCAL is the wire format**, not the daily data model. Ingest catalogs/profiles/component-definitions; export SSP/AP/AR/POA&M. (canvas §3.4)
9. **Manual evidence is first-class.** Manual controls render the same UI surface as automated; lifecycle, ownership, freshness apply equally. (canvas §4.5)
10. **Audit-period freezing.** When an AuditPeriod is frozen, sample populations draw only from evidence with `observed_at ≤ frozen_at`. Live state continues independently. (canvas §8.4)

### Anti-patterns we explicitly reject

Do not propose or implement these. They are documented failures of existing GRC tools. (canvas §1.6, §1.2)

- Policy template libraries dressed as a feature (5 high-signal templates, not 50 placeholder docs)
- AI-generated policy text or audit responses without human approval — see boundary below
- Proprietary collector agents on endpoints (we use osquery / Fleet / read-only APIs)
- Vanity trust centers (defer until v3 unless customers actively demand)
- "Continuous monitoring" that's actually 24-hour polling (event-driven where APIs allow; name the interval honestly)
- Per-framework duplicated controls (violates invariant #1)
- Audit-period evidence pollution (violates audit-period freezing)
- Closed proprietary connectors (defeats the OSS thesis)

### AI-assist boundary (hard)

The platform supports AI assistance for:

- **Suggesting** draft questionnaire answers with **mandatory citations** to specific evidence IDs and/or policy IDs
- **Suggesting** SCF mappings for unmapped questionnaire questions (human approves once; mapping is canonical thereafter)
- **Summarizing** prior responses for similarity matching
- **Drafting** board-report narrative sections (templated, human-approved per section)
- **Explaining** gaps ("evidence covers SCF:IAC-37 but freshness is 95 days")

The platform does NOT:

- Publish any audit-binding artifact without one-click human approval
- Fabricate control coverage that has no evidence backing
- Auto-approve its own mappings
- Use Tenant A's confidential data to seed Tenant B's draft

Schema-level enforcement: `ai_assisted=true` records cannot have `human_approved=true` without `human_approver` set. The canonical shipped adopter of this column set + approval guard is `mcp_write_proposals` (slice 173, migration `20260520030000_mcp_write_proposals.sql`), whose inline `mcp_wp_ai_assist_invariant` CHECK is the reference shape. Slice 498 extracted that predicate into the shared reusable `ai_assist_human_approver_guard` IMMUTABLE function + CHECK template (`internal/llm` + `migrations/sql/20260607000000_ai_generations.sql`); new AI-assist surfaces adopt the function rather than re-authoring the predicate. `questionnaire_answers` does NOT yet carry these columns on `main` — it gains them (adopting the same shared guard) when slice 440 lands the questionnaire answer-suggestion surface. See slice 498's decisions-log D5 (`docs/audit-log/498-llm-foundation-decisions.md`). Audit log shows model name + version + diff between AI draft and final. (canvas §4.6.5)

**Inference backend:** local Ollama is the default (no data leaves deployment). Cloud LLMs (Anthropic / OpenAI / Bedrock) are opt-in per-tenant with a visible banner indicating routing.

#### Board-narrative AI-assist (load-bearing — OQ #14 resolved 2026-05-20)

Board narratives are the highest-risk AI-assist surface because board members are typically non-technical and take outputs at face value. The hallucination cost is asymmetric vs. other AI-assist surfaces. Seven design decisions lock the shape when board-narrative v0 ships:

1. **Input shape = hybrid.** LLM sees a deterministic pre-computation rollup PLUS cited evidence excerpts for every claim. NOT raw evidence records (too expensive, model wanders). NOT pure rollup (compounds hallucination).
2. **Approval granularity = per-section.** Narrative split into numbered sections; each approve/edit/reject independently. NOT per-narrative (too coarse). NOT per-claim (too friction-heavy).
3. **Audit trail = full prompt + full response, every time.** System prompt + evidence inputs + generated draft + operator edits + final approved text. Forensically airtight; storage cost small (few KB per section).
4. **Mandatory citations** for every factual claim — validated to resolve to real evidence/control/risk IDs before the operator sees the draft; unresolved citation rejects the draft.
5. **Numeric claim verification** — every number ("94% fresh", "47 controls", "12 exceptions") auto-checked against the pre-computation; draft auto-rejected if numbers don't match ground truth.
6. **Section-shape enforcement** — LLM constrained to a numbered template; freestyle output rejected.
7. **Editor-mode operator UX** — operator edits inline; cannot approve text with unresolved citations.

**Tone discipline (banned phrases in the system prompt):** the LLM voice for board narratives is measured, factual, slightly defensive. Marketing-y / overly-positive framing is rejected. The non-exhaustive ban list:

- "we are proud to report"
- "exceeded expectations"
- "industry-leading"
- "best-in-class"
- "world-class"
- "robust" (when used as filler, not when describing a specific control posture)
- "leverage" (as a verb, when "use" works)
- any unprompted superlative

Full updated list maintained at slice 182's tone-anti-pattern reference document.

- Repetition discipline: vary recurring terminology in adjacent occurrences. The project's domain jargon ("load-bearing", "first-pass", "tracer-bullet", "diligence the diligence tool") is canonical, but flag if any single term appears 3+ times in one document — at that point the term is wearing thin and a synonym or a more specific phrasing usually reads cleaner.

**Project-specific exceptions:** the persona's Tier 2 list flags some words as AI-isms that this project uses literally. The canonical example is "harness" — slice 178 names the UI honesty audit (Playwright) harness, and downstream slices reference it by that name. Do not rewrite these literal references; the persona's list is supplementary, this project's list is canonical.

**Schema-level extensions when board-narrative v0 ships:** the `ai_assisted=true ↔ human_approver` invariant extends to require additional columns on board-narrative records: `prompt_version TEXT NOT NULL`, `model_name TEXT NOT NULL`, `model_version TEXT NOT NULL`, `model_provider TEXT NOT NULL` (e.g., `'ollama-local'` or `'anthropic-api'`). Old reports stay immutable — versioning is snapshot-at-generation, not retroactive.

**Default local model + refresh cadence:** Llama 3.1 8B Instruct as the default for board narratives at v0 (runs on 8-12GB GPU; commodity hardware). Quality caveat explicitly documented for operators. Cloud LLM opt-in per tenant for higher quality. **Default model recommendation refreshes every 6-12 months** as local models improve — the refresh is a documented maintenance task, not a slice (maintainer reviews + updates the operator docs).

**Implementation timing:** board-narrative v0 is v2+ work. Foundation pre-commitments land via slice 182.

**Forward note (banned-phrase enforcement):** the banned-phrase list above must be wired into the LLM system prompt when board-narrative v0 ships (slice 182's v2 continuation). No enforcement surface exists in v1 — the v1 board narrative is template-only (`internal/board/narrative.go`, a pure `text/template` renderer with no LLM call site). The list is documented here but not yet runtime-enforced; the v2 slice that introduces the call site owns wiring it in.

**This boundary governs the product at runtime, not the development process.** It is constitutional and unchanged.

Separately: an agent building a claim resolves the subjective build-time calls itself (control-text accuracy, UX copy, rule-DSL shape, OSCAL conformance choices) and records them in a decisions log under `docs/audit-log/`, rather than stopping to ask. That is a process choice about _how we build_. It does NOT touch this boundary, which is about _how the shipped product behaves_: the product still never publishes an audit-binding artifact without one-click human approval. Never conflate the two.

(The retired slice workflow called this a `JUDGMENT` slice type, formerly `HITL`. The decisions-log habit survived the workflow that named it; the `Plans/prompts/` templates did not.)

### Licensing constraints (do not violate)

- **SCF**: free standard license — can be bundled. Legal review pending before ship (open question).
- **CCM (CSA)**: opt-in import only. Do not bundle CCM templates without a CSA commercial license.
- **CAIQ (CSA)**: ingest customer-supplied files only. Do not bundle CAIQ templates.
- **SIG (Shared Assessments)**: ingest customer-supplied files only. Members-only license precludes bundling.
- **HECVAT**: free — can be bundled.
- **OpenGRC code**: CC BY-NC-SA — do not copy code. Concepts and patterns may inform our own implementation.
- **security-atlas's own license**: open decision (Apache 2.0 vs AGPL).

---

## Tech stack (locked-in)

| Layer                       | Choice                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | Notes                                                                                                                                                                                                    |
| --------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Backend language**        | Go (platform core)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | Static binary, low operational overhead, strong concurrency for evidence streams                                                                                                                         |
| **Secondary language**      | Python (connector SDK reference + OSCAL bridge via compliance-trestle)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | Bridged from Go via stable gRPC contract                                                                                                                                                                 |
| **Database**                | PostgreSQL 16+                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          | RLS for tenancy, JSONB for evolving evidence, recursive CTEs for UCF graph traversal                                                                                                                     |
| **DB access**               | **sqlc + Atlas** (sqlc pinned to `v1.31.1` in `justfile` — slice 109)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   | Type-safe Go from SQL; declarative migrations. Recursive CTEs and JSONB are first-class. No ORM impedance mismatch.                                                                                      |
| **Object storage**          | S3-compatible                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | For evidence artifacts > 1 MB                                                                                                                                                                            |
| **Analytics (optional v2)** | ClickHouse                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | Behind a read-model interface. Only when evidence-record volume crosses ~10⁹.                                                                                                                            |
| **Event/queue**             | NATS JetStream                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          | Single binary; durable streams; replay for evidence reprocessing                                                                                                                                         |
| **IPC**                     | gRPC                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | Connector SDK contract + Python OSCAL bridge                                                                                                                                                             |
| **Push API**                | REST `POST /v1/evidence:push` + gRPC streaming + CLI + per-language SDKs (Go, Python, TypeScript, Java)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | See `Plans/EVIDENCE_SDK.md`                                                                                                                                                                              |
| **Auth (AuthN)**            | OIDC (relying party only — we are not an IdP). Atlas-AS-as-OIDC-RP authenticates the human via external IdP; atlas-AS-as-issuer mints the atlas JWT.                                                                                                                                                                                                                                                                                                                                                                                                                                                    | Every credible IdP speaks it                                                                                                                                                                             |
| **Authorization Server**    | Internal OAuth 2.0 AS layer issuing JWT access tokens (ES256 per slice 187 decision D1) per RFC 9068 JWT Profile · RFC 8693 Token Exchange (tenant-switch verb) · RFC 7636 PKCE (browser) · RFC 8628 Device Authorization Grant (CLI) · RFC 7009 Revocation · RFC 7662 Introspection. JWT claims carry `atlas:current_tenant_id`, `atlas:available_tenants[]`, `atlas:roles{tenant→[role]}`, `atlas:super_admin`. Foundation lives in `internal/auth/keystore` + `internal/auth/jwt` + `internal/auth/tokensign` + `internal/api/oauth`; JWS library is `github.com/go-jose/go-jose/v4` (slice 187 D2). | Resolves OQ #21 (Reading D, 2026-05-20). Spine: slices 187-192. [ADR-0003](docs/adr/0003-oauth-authorization-server.md). Composes with the OIDC RP — RP authenticates the human; AS mints the atlas JWT. |
| **Auth (AuthZ)**            | RBAC (coarse roles) + ABAC (fine cuts) via OPA                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          | Same OPA engine evaluates control queries and authorization decisions                                                                                                                                    |
| **OPA deployment**          | Embedded Go library (v1)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                | Sidecar / central server is a v2 option                                                                                                                                                                  |
| **Frontend**                | **Next.js 16 App Router + shadcn/ui + Tailwind 4 + TanStack Query** (verified 2026-07-28 against `web/package.json`: `next@16.2.11`, `react@19.2.7`, `eslint@^9` per slice 078)                                                                                                                                                                                                                                                                                                                                                                                                                         | Server Components for data-heavy dashboards; shadcn/ui aligns with mockups                                                                                                                               |
| **Schema registry**         | In-tree Go service (v1), backed by Postgres                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             | Apicurio / external is a v3 option                                                                                                                                                                       |
| **Vector store**            | pgvector (v2 when AI-assist lands)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | Qdrant is a v3 option for large corpora                                                                                                                                                                  |
| **AI inference**            | Local Ollama default (`llama3.1:8b-instruct-q5` baseline)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | Cloud LLM opt-in per-tenant                                                                                                                                                                              |
| **Evidence integrity**      | sha256 content-hash per record (v1) + cosign signing of audit-export bundles                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | Full Sigstore transparency-log in v3                                                                                                                                                                     |
| **Observability**           | OTEL native (traces + metrics), no-op unless `OTEL_EXPORTER_OTLP_ENDPOINT` is set; the `deploy/observability/` bundle ships OTel Collector + Prometheus + Tempo (Grafana + Loki are expected to already exist on the host)                                                                                                                                                                                                                                                                                                                                                                              | Production users route OTEL to their own stack                                                                                                                                                           |
| **Build runner**            | `just` (justfile at root)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | Cross-language; cleaner than Make                                                                                                                                                                        |
| **Go tooling**              | Go modules · `gofmt` · `goimports` · `golangci-lint` (strict)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | Enforced via pre-commit + CI                                                                                                                                                                             |
| **Python tooling**          | `uv` (env + deps) · `ruff` (format + lint)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | Modern Python toolchain                                                                                                                                                                                  |
| **TS tooling**              | `npm` workspaces · `prettier` · `eslint` · `tsc --strict`                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |                                                                                                                                                                                                          |
| **CI/CD**                   | GitHub Actions                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          | Free for OSS; OIDC token issuance for push credentials                                                                                                                                                   |
| **Container**               | Distroless base images; multi-stage builds                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |                                                                                                                                                                                                          |
| **Deployment**              | docker-compose (self-host solo) · Helm chart (K8s SaaS)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | Single VM is the target for v1 self-host                                                                                                                                                                 |
| **Repo shape**              | **Monorepo** (single repo, all components, all languages)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | Cross-cutting changes are one PR                                                                                                                                                                         |
| **Mockup framework**        | Plain HTML + Tailwind via CDN                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | Iteration-1 only. Graduate to shadcn/ui React when frontend code begins.                                                                                                                                 |

---

## Planned repository layout

When code starts (do not scaffold without explicit user approval):

```
security-atlas/
├── AGENTS.md                     # this file (CLAUDE.md is a symlink to it)
├── README.md                     # public-facing (write when code begins)
├── LICENSE                       # decide: Apache 2.0 vs AGPL (open question)
├── justfile                      # cross-language task runner
├── go.work                       # Go workspace (multi-module monorepo)
├── package.json                  # npm workspace root (frontend + TS SDK)
├── pyproject.toml                # uv root for Python
│
├── Plans/                        # planning docs (system of record pre-code)
│   ├── ARCHITECTURE_CANVAS.md   # hub
│   ├── canvas/                   # split sections (01-11 + sources)
│   ├── UCF_GRAPH_MODEL.md       # graph deep dive
│   ├── EVIDENCE_SDK.md          # SDK deep dive
│   └── _archive/mockups/         # archived iteration-1 HTML mockups (web/ is canonical)
│
├── cmd/                          # Go main entrypoints
│   ├── atlas/                    # platform binary
│   ├── atlas-cli/                # CLI (`security-atlas-cli evidence push`, etc.)
│   └── atlas-oscal/              # OSCAL bridge (talks to Python via gRPC)
│
├── internal/                     # private Go packages
│   ├── catalog/                  # SCF + framework versioning
│   ├── evidence/                 # ledger + ingestion stage
│   ├── eval/                     # evaluation stage
│   ├── ucf/                      # graph queries
│   ├── scope/                    # scope + framework-scope
│   ├── risk/, policy/, audit/, board/
│   ├── auth/                     # OIDC RP + RBAC + ABAC via OPA
│   ├── tenancy/                  # RLS context plumbing
│   └── api/                      # HTTP + gRPC handlers
│
├── pkg/                          # public Go packages
│   └── sdk-go/                   # Go push SDK
│
├── connectors/                   # per-connector implementations (any language)
│   ├── aws/, github/, okta/, gcp/, azure/, k8s/
│   ├── osquery/, jamf/, intune/
│   ├── jira/, linear/, slack/
│   ├── 1password/, bitwarden/
│   ├── datadog/, pagerduty/, grafana/
│   ├── rippling/, bamboohr/, workday/
│   └── manual/                   # CSV / S3 / SFTP / upload
│
├── sdk/                          # non-Go SDKs
│   ├── python/                   # pyatlas
│   ├── typescript/               # @security-atlas/sdk
│   └── java/                     # v2
│
├── web/                          # Next.js 16 App Router frontend
│   ├── app/                      # routes
│   ├── components/               # shadcn/ui + custom
│   ├── lib/                      # client utilities
│   └── ...
│
├── oscal-bridge/                 # Python service wrapping compliance-trestle
│
├── proto/                        # gRPC protobuf definitions
│
├── schemas/                      # JSON Schemas for evidence_kind
│   ├── sast.scan_result.v1.json
│   ├── access_review.completion.v1.json
│   └── ...
│
├── migrations/                   # Atlas declarative migrations
│   └── schema.hcl
│
├── policies/                     # OPA Rego — both control policies and authz
│
├── deploy/
│   ├── docker/                   # Dockerfiles + docker-compose
│   └── helm/                     # Helm chart
│
├── .github/
│   └── workflows/                # CI: build, test, lint, release
│
└── docs/                         # generated docs site (mkdocs-material or Docusaurus — open)
```

---

## Working norms in this repo

### Where a change goes

| Kind of change                                             | Lands in                                                                                                                |
| ---------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| A new thing the platform must be true of                   | A claim in `isa/` — an epic `isa/<name>.md` for a feature, `isa/ISA.md` only for something true of the whole initiative |
| The falsifier for a claim                                  | A probe under `isa/probes/`, named in that ISA's Test Strategy table                                                    |
| Design intent behind a claim                               | The canvas section it belongs to, under `Plans/canvas/`                                                                 |
| The trade-off behind a ratified decision                   | An ADR at `docs/adr/NNNN-*.md`                                                                                          |
| A subjective build-time call made while satisfying a claim | A decisions log at `docs/audit-log/`                                                                                    |

Claims state what is true, not what to do. An epic ISA inherits the Constraints
in `isa/ISA.md` and cannot violate them. Anything true of one feature belongs in
that feature's epic, never in the initiative ISA.

**An ISA that is not on `origin/main` does not exist.** The engine reads
`isa/*.md` from the base branch, so a claim on a PR branch is a draft no fire can
read — and a fire provisioned against it gets a worktree with no `isa/` in it.
This is a real 2026-08-24 failure in this repo, not a hypothetical.

### Editing `Plans/`

1. **Canvas (`Plans/canvas/*.md`) edits** — write to the split files, not the hub. The hub (`Plans/ARCHITECTURE_CANVAS.md`) is an index — only edit it for executive summary / navigation / load-bearing-decisions changes.
2. **Companion docs** (`UCF_GRAPH_MODEL.md`, `EVIDENCE_SDK.md`) stay at `Plans/` root, not under `canvas/`.
3. **Mockups (archived to `Plans/_archive/mockups/`)** were iteration-1 HTML; the production frontend now lives at `web/` and is canonical. Treat the mockups as historical reference, not production code. They were relocated out of the active tree (slice 437) because per-page divergence between a mockup and the shipped `web/` page is expected — such divergence is **NOT fileable drift** (it was a recurring false-drift source: slices 216/220/231/245/258/259). See `Plans/_archive/mockups/README.md` before filing any mockup-vs-`web/` finding.
4. **New architectural decisions** land as ADRs under `docs/adr/NNNN-*.md` (per the documentation discipline); the canvas captures the resolved invariant, the ADR captures the trade-off context.

### Spine ordering (already executed; left as the historical record)

The v1 spine was built in this order — preserved here so future contributors understand the dependency shape:

1. Bootstrap the monorepo skeleton (slice 001 — `justfile` + `go.work` + `package.json` + `pyproject.toml` + empty directory structure + CI workflows).
2. Schema + migrations for the six primitives (Control, Risk, Evidence, Scope, Framework, Policy) + FrameworkScope before any feature work (slice 002).
3. Evidence SDK contract — proto definitions + Go push client + CLI (slice 003) — before any connector.
4. First connector: AWS, deepest demand, well-documented APIs (slice 004).
5. Frontend bootstrap (slice 005) after the platform had a real API to talk to.

### Style

- **No emojis** in code, docs, or commit messages unless the user explicitly requests them.
- **Markdown over prose:** prefer tables, lists, and short paragraphs over walls of text.
- **Cite sources** when making factual claims (versions, license terms, vendor behavior). Sources live in `Plans/canvas/sources.md`.
- **Conventional Commits** (`feat:`, `fix:`, `docs:`, `chore:`, etc.). Spec work carries the `isa:` prefix (e.g. `isa: assessor delivery, eight claims with falsifiers`).
- **Co-authored-by** trailer on AI-assisted commits.
- **DCO sign-off (required).** Every commit MUST carry a `Signed-off-by:` trailer matching the commit author (`git commit -s`); the project enforces the [Developer Certificate of Origin](https://developercertificate.org/) via the DCO check (see `CONTRIBUTING.md` §DCO). The sign-off email MUST match the author email, so the repo's git identity must be the human contributor (`Matt Goodrich <matt@mattgoodrich.com>`), never a bot — do NOT set a local `user.name`/`user.email` override. AI-assisted commits carry BOTH trailers, e.g.:

  ```
  Co-Authored-By: Claude Opus 4.8 (1M context) <noreply@anthropic.com>
  Signed-off-by: Matt Goodrich <matt@mattgoodrich.com>
  ```

### Branching

- `main` is the only long-lived branch.
- Feature branches: `<area>/<short-description>` (e.g., `evidence/sdk-push-protocol`, `ucf/scf-importer`).
- Squash-merge to main with rewritten Conventional Commit messages.

### Asking for help vs. acting

- **Read first.** If a design question lives in the canvas, surface what the canvas says before proposing alternatives.
- **Ask before scaffolding.** Repo structure, new dependencies, new top-level dirs — confirm before creating.
- **Ask before destructive operations.** Deleting files, rewriting commits, force-pushing. Especially in `Plans/`.
- **Don't invent.** If a tech-stack choice isn't here and isn't in `Plans/canvas/09-tech-stack.md`, ask.

---

## Testing discipline (four enforced surfaces)

Slice 069 ratchets the project's verification surfaces from "tests exist" to "tests gate merges". Every PR resolves four named checks before branch-protection unlocks the merge button.

| Surface             | Entry point                                                                                      | What it covers                                                                          | Floor / gate                                                                                     |
| ------------------- | ------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| Go unit             | `go test ./...` (CI: `Go · build + test`)                                                        | Per-package Go logic                                                                    | Per-package floor in `cmd/scripts/coverage-thresholds.json`; gate is `cmd/scripts/coverage-gate` |
| Go integration      | `go test -count=1 -tags=integration -p 1 ./internal/...` (CI: `Go · integration (Postgres RLS)`) | RLS, migrations, Postgres-backed handlers, real services (NATS + MinIO)                 | No coverage gate yet; presence-of-tests is the gate (CI fails on test failure)                   |
| Frontend vitest     | `npm run test` from `web/` (CI: `Frontend · vitest`)                                             | Module-level web logic: BFF route handlers, `lib/api.ts`, `lib/api/bff.ts`              | No coverage gate yet; CI uploads `coverage-summary.json` as an artifact to inform follow-up      |
| Frontend Playwright | `npm run test:e2e` from `web/` (CI: `Frontend · Playwright e2e`)                                 | User flows: dashboard, control detail, audit workspace, risk hierarchy, admin bootstrap | CI fails on spec failure; failed runs upload HTML report + traces as artifacts                   |

**Where each lives:**

- Go unit tests: `internal/<pkg>/*_test.go` (no build tags)
- Go integration tests: `internal/<pkg>/*_test.go` with `//go:build integration`
- Frontend vitest: `web/lib/**/*.test.ts`, `web/app/api/**/*.test.ts` (vitest config: `web/vitest.config.ts`)
- Frontend Playwright: `web/e2e/*.spec.ts` (Playwright config: `web/playwright.config.ts`; runner docs: `web/e2e/README.md`)
- Vitest-vs-Playwright decision matrix: `web/testing.md`

**Raising a coverage floor (Go):** write the missing tests in the SAME PR as the floor lift. Do NOT lift a threshold without writing the tests; do NOT write tests in a PR that does not lift the threshold (the gate is a ratchet — it must monotonically increase).

**Adding a new e2e spec:** see `web/e2e/README.md`. Spec preconditions (seed data, test bearers) must be establishable by the docker-compose bring-up; if a spec needs preconditions the bootstrap cannot provide, file a spillover slice for the seed harness rather than relaxing the spec.

### Test-tier conventions

Slice 353 formalizes four conventions surfaced by slice 333's QA strategy audit (`docs/audits/333-qa-strategy-gap-analysis.md`). These are conventions, not new gates — they document patterns already practiced so they stop being rediscovered per-package. Cross-references slice 334 (`docs/audits/334-test-framework-review.md`) where the framework-level finding overlaps.

- **Pure-Go pre-DB unit convention (Q-2).** The canonical way to lift a package's coverage floor is to add a `helpers_test.go` alongside the integration suite that exercises the package's pure-Go branches (validators, normalizers, formatters, predicate guards, pre-transaction input checks) with fast `t.Parallel()` table tests — no Postgres, no build tag. This is the slice 290 / 297 / 310 / 313 / 315 / 318 / 320 pattern. When raising a floor, prefer adding pure-Go unit branches first (fast feedback, no `-p 1` serialization cost) and only reach for additional integration assertions when the branch genuinely requires real services. The integration tier stays the safety net; the pure-Go base is the fast loop.

- **Component-test surface (Q-3 — decided OUT of scope).** `web/vitest.config.ts` pins `environment: "node"` (slice 069 P0-A3): vitest is a node-only module-logic tier (BFF route handlers, `lib/api.ts`, `lib/api/bff.ts`) — no JSX, no DOM. React component-level tests (React Testing Library + a `happy-dom` vitest project) are **explicitly OUT of scope for v1**. The Playwright e2e tier is the de facto component-test tier: a misnamed testid, a missing ARIA attribute, or a `<Button>` variant regression is caught there. The cost (a component regression costs an e2e spec's ~3-5s rather than a ~50ms unit) is accepted for v1. Revisit if/when component-level churn makes the e2e tier's wall-clock the bottleneck; that revisit is a slice, not a drift.

- **Integration enrolment policy (Q-7).** Every Go package that imports `internal/db/dbx` or sets `app.current_tenant` **SHOULD** ship an `integration_test.go` (`//go:build integration`) and enrol it in the integration job's package list. The enforcement mechanism is the slice 345 discovery primitive (`scripts/audit-integration-enrolment.sh` + the `integration-enrolment-check` CI job), which fails when a tagged package is neither enrolled nor on its `KNOWN_UNENROLLED` ratchet. The policy is "ship the integration test by default; the discovery primitive catches the package that forgets." Draining the `KNOWN_UNENROLLED` backlog is slice 390's job. See also `CONTRIBUTING.md` "Integration-test enrolment".

- **Integration tier retry policy (Q-16 — decided: no retry, investigate every flake).** The Go integration tier (`go test -count=1 -tags=integration -p 1 ./internal/...`) has **no `-retry`**: a flake there is a hard fail and is investigated to root cause (the slice 340 / 341 chromedp pattern). This is deliberate and asymmetric with the Playwright tier (`retries: isCI ? 1 : 0` in `web/playwright.config.ts`): real-services races (NATS startup, Postgres `pg_isready`, MinIO bucket-create) are the kind of flake whose root cause is usually a real bring-up ordering bug worth fixing once, not papering over with a retry. The flake-budget dashboard (slice 352) tracks the aggregate rate so the "investigate now?" call is mechanical, not per-incident judgment.

### Flake budget

Slice 352 formalizes the per-surface flake budget proposed in slice 333's QA audit. The aggregate-rate signal lives at [`docs/flake-budget.md`](docs/flake-budget.md); the weekly-refreshed dashboard at [`docs/flake-budget-dashboard.md`](docs/flake-budget-dashboard.md) is generated by [`scripts/flake-counter.sh`](scripts/flake-counter.sh) via [`.github/workflows/flake-counter.yml`](.github/workflows/flake-counter.yml). The budget does **not** relax the merge-block bar — every flake still blocks the merge it occurs on; the budget tracks the aggregate rate so that "is this worth investigating?" becomes a mechanical decision (trigger threshold crossed = `flake-investigation` issue filed automatically) rather than per-incident judgment. Updates to the budget table itself require a slice; the dashboard is a derived artifact.

### Defect detection-tier classification

Every decisions log under `docs/audit-log/` carries two fields: `detection_tier_actual` (where a bug found during the work WAS caught) and `detection_tier_target` (where it SHOULD have been caught). Allowed values: `unit`, `integration`, `playwright`, `contract`, `manual_review`, `production`, `none` (no bug surfaced). Originally slice 353 (Q-13 from slice 333's audit); the convention outlived the slice workflow that introduced it. Aggregated over time, a recurring `target=unit, actual=production` pattern is a coverage-tier gap; a recurring `target=integration, actual=fix_forward` pattern is an integration-enrolment gap (Q-7). The cost is one line per decisions log; the payoff is an aggregate signal the project lacks today (slice 333 Theme 3). The companion fix-forward-rate metric (Q-14) is tracked in [`docs/fix-forward-rate.md`](docs/fix-forward-rate.md).

---

## Open decisions remaining (track and resolve before relevant code lands)

These are explicitly deferred. Do not pick one unilaterally. (Full list: `Plans/canvas/11-open-questions.md`.)

| Decision                                                                      | Decide before…                                                                                                                                                                                                                                                                                          |
| ----------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Project license (Apache 2.0 vs AGPL)                                          | First public code push beyond Plans/                                                                                                                                                                                                                                                                    |
| SCF redistribution terms (legal review)                                       | Bundling SCF catalog in releases                                                                                                                                                                                                                                                                        |
| Hosted offering or pure OSS governance                                        | Public launch                                                                                                                                                                                                                                                                                           |
| FrameworkScope ownership workflow UX                                          | PCI/HIPAA modules ship                                                                                                                                                                                                                                                                                  |
| Push credential issuance UX (API key rotation, scoping, revocation)           | Push CLI ships                                                                                                                                                                                                                                                                                          |
| Schema-registry governance for community `evidence_kind`s                     | Community connectors land                                                                                                                                                                                                                                                                               |
| AI-assistance boundary in contributor docs                                    | First AI feature lands                                                                                                                                                                                                                                                                                  |
| ~~Risk-methodology default lock (NIST 800-30 + 5x5 + dollar-banded vs FAIR)~~ | RESOLVED 2026-07-28 (OPENENGINE-596): **NIST 800-30 remains the default; FAIR is supported as a separate dollar-exposure methodology and is not normalized into the 5x5 rollup**. See [`docs/audit-log/596-fair-risk-methodology-decisions.md`](docs/audit-log/596-fair-risk-methodology-decisions.md). |
| Privacy module shape (sibling vs first-class)                                 | GDPR support work begins                                                                                                                                                                                                                                                                                |
| Disclosure / breach-notification workflow shape                               | HIPAA / GDPR Art. 33 work                                                                                                                                                                                                                                                                               |
| CCM / FedRAMP elevation timing                                                | When user demand surfaces                                                                                                                                                                                                                                                                               |
| Control catalog governance (community-contributed controls, verified tier)    | Public marketplace conversation                                                                                                                                                                                                                                                                         |
| ~~Docs site generator (mkdocs Material vs Docusaurus)~~                       | RESOLVED 2026-05-14 (slice 058): **mkdocs Material**. See [`Plans/canvas/11-open-questions.md`](Plans/canvas/11-open-questions.md) item 20 + [`docs/audit-log/058-user-docs-scaffold-decisions.md`](docs/audit-log/058-user-docs-scaffold-decisions.md).                                                |

---

## How work lands (push + PR)

Work in this repo is scoped as **claims**. Each claim names what is true when
it is satisfied, the falsifier that would show it is not, and the probe that
answers the question. The engine reads `isa/*.md` from `origin/main` and turns
each claim into a work item; nothing writes a terminal state except the
computation that reads probe results.

Three rules carry most of the weight, and they are structural rather than
advisory:

- **An implementer satisfies a claim and never adds, weakens or rewords one.**
  If satisfying a claim requires changing it, that is a finding to report, not
  an edit to make. Propose; the engine appends.
- **A named probe that does not exist yet is correct.** `isa/check-probes.sh`
  reports it as MISSING, which is a third value and not a pass. Naming the
  probe is how a machine-checkable claim avoids being misfiled as `manual`.
- **A claim closes on a probe that has been observed failing and then passing.**
  A probe that has only ever passed proves nothing about the claim.

The mechanics:

- Feature branch `<area>/<short-description>` off `main` (the only long-lived
  branch). Engine fires use the runner-provided branch and work in a worktree
  under `~/Development/.engine-worktrees/`, never in this checkout.
- Conventional Commit messages, DCO `Signed-off-by` (`git commit -s`) plus
  `Co-Authored-By` on AI-assisted commits — see "Style" above for the exact
  trailer rules.
- A user-visible change adds a changelog fragment,
  `changelog.d/<pr-or-issue>.<type>.md`, and never edits `CHANGELOG.md`.
  A PR with nothing user-visible takes the `no-changelog` label instead. The
  `changelog-fragment` check enforces it; `changelog.d/README.md` has the
  format.
- Push the branch and open a PR to `main`. Nothing auto-merges past the checks.
- Merge is squash-merge, gated on the four required checks (see "Testing
  discipline"): `Go · build + test`, `Go · integration (Postgres RLS)`,
  `Frontend · vitest`, `Frontend · Playwright e2e`.
- Subjective build-time calls go in a decisions log under `docs/audit-log/`
  rather than blocking the merge on a human.

The engine's own contract — fire lifecycle, authority boundaries, routing,
handoff — lives in the `engine` repo and is referenced here, not restated.

## ISA probes

`isa/run-probes.sh` runs every probe in `isa/probes/`. CI runs it in the
`ISA · probes` job against the same migrated Postgres the integration shards
get, with `$DATABASE_URL` and `$DATABASE_URL_APP` set, so `service`-tier SQL
probes run for real. NATS and MinIO are not started; the PR that lands the
first probe needing either adds it to the job. The job has no path filter and is in
`CI · merge-gate`'s `needs:`, so it gates every PR, docs-only ones included.

It blocks a merge on ONE thing: a probe for a claim ticked `- [x]` reporting
that claim false. An open claim's probe exiting 1 is the expected state -- the
falsifier is written before the feature -- and exit 3 means unrunnable (no
database, no toolchain, no credentials) and is never a failure. Every probe
follows that contract: exit 0 holds, exit 1 false, exit 3 cannot run. Any
other non-zero is treated as false, so a probe maps toolchain and network
failures (a `go run` module download, a missing binary) to exit 3 itself.

`isa/check-probes.sh` runs first and blocks on the probe files and the Test
Strategy tables disagreeing: two probes answering one claim (COLLISION), a
probe no row references (ORPHAN), or a probe piping into `grep -q` under
`pipefail` (SIGPIPE-RACE). A row naming a file that is not there (MISSING) is
printed but does not block, because naming a not-yet-written probe is correct.

Both scripts are ported from tend with the same semantics; tend's AGENTS.md
records the failures that shaped them.

**Before writing a probe, check whether the claim already has one.** The Test
Strategy table in the epic is the authority, not the `isa/probes/` listing.

**Never pipe into `grep -q` in a probe.** `grep -q` exits on its first match
and closes the pipe, so the writer on the left dies of SIGPIPE, `pipefail` makes
that the pipeline's status, and the `if` reads a match as no match, depending
on payload size and machine load. Use `grep -q PAT <<<"$var"`, or drop `-q` and
redirect to `/dev/null`.

Locally, `bash isa/run-probes.sh` runs everything; SQL probes exit 3 until
`just db-up`, `just migrate-up` and the two database URLs are in place.

## How to verify done

Before claiming completion:

1. `just ci` exits 0 (lint + unit tests + build — no services needed).
2. If the change touches Postgres-backed code (`internal/db/dbx` importers,
   RLS, migrations, handlers): run the integration harness —
   `just db-up`, export `$DATABASE_URL` + `$DATABASE_URL_APP`,
   `just migrate-up`, then `just test-integration [packages...]`. The recipe
   fails when either URL is unset; a plain `go test -tags=integration` still
   skips and exits 0, so confirm those tests actually RAN.
   The full CI-shaped sweep is `go test -count=1 -tags=integration -p 1 ./internal/...`.
3. If the change touches `web/`: `cd web && npm test`, and `npm run test:e2e`
   for user-flow changes.
4. New tenant-scoped tables carry RLS policies (`just audit-rls` must stay
   green); packages importing `internal/db/dbx` are enrolled per
   `just audit-integration-enrolment`.
5. The PR turns all four required checks green — that, not local output, is
   the completion receipt.

## Gotchas

- **Never edit the top of `CHANGELOG.md`.** Every PR that did conflicted with
  every other PR in flight, at the cost of a re-merge and a full CI cycle each
  (#2357). Add `changelog.d/<pr-or-issue>.<type>.md`; the fragments are
  assembled into `CHANGELOG.md` only at release time.

- **`docs/issues/` is history.** Slice docs, `_STATUS.md`, `_INDEX.md`,
  `_events.jsonl` and `Plans/prompts/` record a retired workflow. They are
  accurate about what was built and wrong about how to build. Never add to them
  or edit them; state new work as a claim in `isa/`.
- **An ISA off `origin/main` is invisible.** The engine reads `isa/*.md` from
  the base branch. A claim that lives only on a PR branch is a draft, and a fire
  provisioned against it gets a worktree with no `isa/` directory. Land the ISA
  before expecting anything to be filed against it.
- **Mockup-vs-`web/` divergence is NOT fileable drift.** The archived HTML
  mockups (`Plans/_archive/mockups/`) are historical; `web/` is canonical.
  This was a recurring false-drift source (slices 216/220/231/245/258/259).
- **Local integration ≠ CI integration.** `just test-integration` covers
  `./internal/db/...` by default (pass packages for others); CI runs `./internal/...` with NATS + MinIO too.
  A change outside `internal/db` can pass locally and fail the CI tier.
- **Version pins are load-bearing.** sqlc is pinned (`SQLC_VERSION` in the
  justfile) — regenerating `internal/db/dbx` with any other version produces
  spurious diffs; golangci-lint is pinned in lockstep with CI. Bump either
  only in a dedicated slice that updates both pin sites.
- **The coverage gate is a ratchet.** Never lift a floor in
  `cmd/scripts/coverage-thresholds.json` without the tests in the same PR,
  and never add the tests without the lift.
- **Integration flakes are hard fails.** The Go integration tier has no
  retry by design; investigate to root cause, don't re-run to green.
- **DCO identity:** the sign-off email must match the commit author
  (`Matt Goodrich <matt@mattgoodrich.com>`); never set a bot
  `user.name`/`user.email` override in this repo.
- **`ai_assisted`/`human_approved` guard:** new AI-assist surfaces adopt the
  shared `ai_assist_human_approver_guard` CHECK function; do not re-author
  the predicate inline (slice 498).

---

## Agent skills

### Issue tracker

GitHub Issues on `mgoodric/security-atlas`, via the `gh` CLI; `isa/` remains the system of record for claims. See `docs/agents/issue-tracker.md`.

### Triage labels

The five canonical triage roles, each label string equal to its own name. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.

---

## Quick references

- Repo on GitHub: https://github.com/mgoodric/security-atlas (private)
- Initiative ISA: `isa/ISA.md` · epics: `isa/<name>.md`
- Canvas hub: `Plans/ARCHITECTURE_CANVAS.md`
- Mockups (archived): open `Plans/_archive/mockups/index.html` in a browser

---

**When in doubt:** read the canvas section relevant to the question, then ask before guessing. The design is opinionated for a reason — most ambiguity is resolved in `Plans/`, not invented at the keyboard.
