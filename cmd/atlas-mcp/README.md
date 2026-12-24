# atlas-mcp

Model Context Protocol (MCP) server for security-atlas — stdio transport,
thirteen read-only tools (slice 172, widened since) plus
eight write-proposal tools (slice 173, widened since) that wrap the platform's existing HTTP API.

**Status: EXPERIMENTAL (slices 172 + 173).** The tool surface, input
schemas, and response shapes are subject to change while the surface is
in 30-day soak (per the slice 116 advisory-vs-required pattern). Pin your
MCP client config to a specific `atlas-mcp` version while the surface
stabilizes.

**Write tools require HITL approval.** Every write tool files a proposal
at `state='ai_proposed'`; no audit-binding artifact is published until
a tenant admin clicks Approve in the web app. No tool confirms, and the server
refuses confirmation from any token that is not a web sign-in (#3230). It can't
detect a person handing an assistant their browser session or password, so
don't. The schema-level CHECK constraint `mcp_wp_ai_assist_invariant` requires
a named approver at the database layer. See
`docs/audit-log/3230-web-sign-in-confirm-decisions.md`.

## What it does

`atlas-mcp` is a small Go binary that speaks
[MCP](https://modelcontextprotocol.io) over stdin/stdout. An MCP
client (Claude Desktop, Claude Code, or any other MCP-aware tool)
launches it as a subprocess, passes credentials via env or a file, and consumes
JSON-RPC responses from stdout.

All twenty-one tools wrap existing security-atlas HTTP endpoints; nothing
new is mutated at the platform layer without a corresponding handler.
RLS-based tenant isolation is enforced by the platform; the MCP server
is a 1-tenant-per-process veneer over that surface.

### Untrusted data (#3249)

Every successful `tools/call` result, and every platform error with a body, is a
JSON object carrying a `_untrusted_data` notice, added in `internal/mcp` where
all calls pass, so a tool does not opt in. Such an error is returned as
`{"_untrusted_data", "error", "platform_response"}`. Other errors (bad
arguments, "control not found", a refused API key) stay plain text.
`initialize` states the rule in `instructions`.

### Read tools

The read surface started with six tools in slice 172 and widened
to the rest of the program (see `docs-site/docs/mcp.md`).

| Tool                     | Wraps endpoint                                         | Returns                                                                                                                  |
| ------------------------ | ------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------ |
| `list_controls`          | `GET /v1/controls?include=state`                       | Active controls with state, freshness, last evaluation, owner, frameworks; filters `state`, `freshness`                  |
| `get_control`            | `GET /v1/controls?ref=`, `GET /v1/controls/{id}/state` | One control by SCF code, organisation ID, bundle ID or UUID, and why it is in its state                                  |
| `list_needs_attention`   | `GET /v1/needs-attention`                              | The dashboard's ranked needs-attention list                                                                              |
| `list_risks`             | `GET /v1/risks`                                        | Tenant risks, roll-ups excluded; `status`→`?treatment=`, `category`→`?category=`, `include_rollups`→`?include_rollups=`  |
| `get_risk`               | `GET /v1/risks/{id}`                                   | One risk + linked controls + (optional) residual derive                                                                  |
| `list_risk_categories`   | `GET /v1/risks/categories`                             | The organisation's own risk categories: valid `category` values for `create_risk` (slug or name) and `list_risks` (slug) |
| `list_evidence`          | `GET /v1/evidence`                                     | Evidence ledger window, each row naming its control; **never includes `payload_json`**                                   |
| `list_audit_periods`     | `GET /v1/audit-periods`                                | Tenant audit periods with freeze metadata                                                                                |
| `list_policies`          | `GET /v1/policies`                                     | The policy library with acknowledgment state                                                                             |
| `list_vendors`           | `GET /v1/vendors`                                      | The vendor register with review cadence                                                                                  |
| `list_exceptions`        | `GET /v1/exceptions`                                   | Accepted non-compliance + compensating controls and expiry                                                               |
| `list_action_plans`      | `GET /v1/action-plans`                                 | Forward-looking remediation commitments (OSCAL POA&M)                                                                    |
| `list_framework_posture` | `GET /v1/frameworks/posture`                           | Coverage posture for each framework                                                                                      |

Defaults: list tools return up to 100 results; pass `limit=N`
(max 500) to override. Asking for more than 500 returns a tool error
(P0-A9 — no "give me all" footgun). `list_needs_attention` allows at most
100, and `list_evidence` pages at 200 and covers the last 30 days unless
`since` is set. A result that was cut short has `capped: true`.

### Write tools (slice 173 — HITL approval, Pattern A draft-then-confirm)

| Tool                    | Wraps endpoint                               | Effect                                                               |
| ----------------------- | -------------------------------------------- | -------------------------------------------------------------------- |
| `create_risk`           | `POST /v1/mcp/write-proposals`               | Files a draft risk; state=`ai_proposed`                              |
| `update_control_state`  | `POST /v1/mcp/write-proposals`               | Files a draft override record (evidence); only a record is added     |
| `push_evidence`         | `POST /v1/mcp/write-proposals`               | Files a draft evidence record append                                 |
| `update_risk_treatment` | `POST /v1/mcp/write-proposals`               | Files a draft treatment + owner change                               |
| `link_child_risks`      | `POST /v1/mcp/write-proposals`               | Files a draft attach of existing risks under an existing parent risk |
| `unlink_child_risk`     | `POST /v1/mcp/write-proposals`               | Files a draft detach of one child risk from its parent               |
| `list_my_proposals`     | `GET /v1/mcp/write-proposals?mine=true`      | The proposals you filed, with their state                            |
| `withdraw_proposal`     | `POST /v1/mcp/write-proposals/{id}/withdraw` | Withdraws your own pending proposal; audit-logged                    |

**HITL flow.** Write tools NEVER commit to the canonical tables directly.
Each write inserts a row into `mcp_write_proposals` with `state=
'ai_proposed', ai_assisted=true, human_approved=false, human_approver=
NULL`. A tenant admin (`authz.IsTenantAdmin`, enforced at both the
engine and the handler since #2428) confirms with the web app's Approve button;
the reply's `approval_url` links to the proposal. The platform then runs the
canonical Applier inside the same transaction as the state flip; a failure rolls
the proposal back to `ai_proposed`.

**Schema-level enforcement.** The CHECK constraint
`mcp_wp_ai_assist_invariant` blocks any row that claims `ai_assisted=true
AND human_approved=true` without `human_approver` set. This is the
database-level peer to CLAUDE.md's "AI-assist boundary (hard)".

**User-Agent.** Write tools send `User-Agent: atlas-mcp/<version> (mcp;
ai_assisted=write)` — distinct from the read tools'
`atlas-mcp/<version> (mcp; ai_assisted=read-only)`. Platform-side audit
aggregators distinguish the two.

**Checked when filed.** Input the applier would refuse returns a `400`
naming the field, and nothing is stored.

**Pending-cap.** Each person may have at most 5 proposals at
`state=ai_proposed` at once, across all their tokens (a credential that
belongs to no user is counted by itself). A sixth returns a `429` tool
error; free a place with `withdraw_proposal`, or ask a tenant admin to
confirm or reject one.

## Install

Download the signed release binary:

```bash
version="vX.Y.Z"
os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
  x86_64) arch="amd64" ;;
  aarch64|arm64) arch="arm64" ;;
esac

gh release download "$version" \
  --repo mgoodric/security-atlas \
  --pattern "atlas-mcp_${version#v}_${os}_${arch}.tar.gz" \
  --pattern "security-atlas_${version#v}_checksums.txt" \
  --pattern "security-atlas_${version#v}_checksums.txt.sigstore.json"

cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/mgoodric/security-atlas/\.github/workflows/release\.yml@refs/tags/v[0-9].*$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle "security-atlas_${version#v}_checksums.txt.sigstore.json" \
  "security-atlas_${version#v}_checksums.txt"

if command -v sha256sum >/dev/null 2>&1; then
  sha256sum -c --ignore-missing "security-atlas_${version#v}_checksums.txt"
else
  grep "atlas-mcp_${version#v}_${os}_${arch}.tar.gz" "security-atlas_${version#v}_checksums.txt" | shasum -a 256 -c -
fi
tar -xzf "atlas-mcp_${version#v}_${os}_${arch}.tar.gz"
install -m 0755 atlas-mcp /usr/local/bin/atlas-mcp
```

Fallback: build from source from a checked-out release tag:

```bash
go build -o /usr/local/bin/atlas-mcp ./cmd/atlas-mcp
```

## Configure credentials

Create a personal API key in the web app under **Settings > AI assistants**.
The full walk-through, including which role to give it, is in the
[MCP server guide](../../docs-site/docs/mcp.md#setup).

`atlas-mcp` takes the key from an environment variable or a file. **No flag
takes a credential value**, because flags are visible in `ps` (P0-A1).

| Source                  | Holds                                 |
| ----------------------- | ------------------------------------- |
| `--api-key-file <path>` | A personal API key. `~/` is expanded. |
| `ATLAS_API_KEY`         | A personal API key.                   |
| `--token-file <path>`   | A fixed access token (JWT).           |
| `ATLAS_BEARER_TOKEN`    | A fixed access token (JWT).           |

A file flag beats the environment, and a key beats a token. Passing both
file flags is an error.

With a key, `atlas-mcp` exchanges it at `POST <base-url>/oauth/token` on the
first tool call and replaces the token a minute before it expires, with no
restart. A `401` to a token is retried once with a new one. A key the server
refuses becomes a tool error that says so and where to create another. A
fixed token is sent as it is and stops working when it expires, within an
hour.

`ATLAS_BASE_URL` (or `--base-url`) is the web app's address or the API's;
both serve `/v1` and `/oauth/token`. It defaults to `http://localhost:8080`.

`ATLAS_MCP_AI_MODEL_NAME` and `ATLAS_MCP_AI_MODEL_VERSION` (optional) set the
model identity the write tools store on every proposal.

## Claude Desktop config

```json
{
  "mcpServers": {
    "security-atlas": {
      "command": "/usr/local/bin/atlas-mcp",
      "env": {
        "ATLAS_BASE_URL": "http://localhost:3000",
        "ATLAS_API_KEY": "paste-your-key-here"
      }
    }
  }
}
```

## Claude Code config

Save the key to a file first (see the guide), then:

```bash
claude mcp add --scope user security-atlas -- /usr/local/bin/atlas-mcp \
  --base-url http://localhost:3000 \
  --api-key-file "$HOME/.config/atlas/assistant-key"
```

## What gets logged where

The MCP server emits two distinct log streams:

- **stdout** is the JSON-RPC wire — every byte goes to the MCP client.
  Never log anything else here.
- **stderr** is captured by the MCP client's session log. The MCP
  server writes exactly one line per tool call:

  ```
  atlas-mcp tool=list_controls duration_ms=42 status=ok
  ```

  Per P0-A7, **tool arguments and result bodies are NEVER logged to
  stderr.** The platform's per-request HTTP access log (server side)
  is the authoritative record of who asked for what; correlate via
  the `atlas-mcp/<version> (mcp; ai_assisted=read-only)` User-Agent.

## Protocol coverage

`atlas-mcp` implements the subset of MCP needed for tool-only servers
at protocol revision `2024-11-05`:

- `initialize` (handshake)
- `tools/list`
- `tools/call`
- `notifications/initialized` (client → server, no response)

Resources, prompts, sampling, completion, and logging notifications
are NOT implemented. Adding any of them is a separately-merged
follow-on (see [`docs/audit-log/172-mcp-server-decisions.md`](../../docs/audit-log/172-mcp-server-decisions.md)
"D2 — MCP framework" for the hand-rolled-vs-library rationale).

## Versioning + stability

Slice 172 ships the foundation as **experimental**. While in soak:

- The tool set is fixed per release. New tools require their own slice —
  the read surface has been widened this way since slice 172.
- Input schemas are governed by the snapshot at
  `internal/mcp/testdata/tools.golden.json`. The CI gate (slice 172
  AC-15) blocks unintentional drift; intentional changes must
  regenerate the snapshot AND be additive.
- The protocol revision is pinned to `2024-11-05`. A protocol bump
  will be a separately-merged slice.
- The `User-Agent` template is part of the platform/MCP contract —
  do not change `(mcp; ai_assisted=read-only)` without coordinating
  with the platform-side log filter that consumes it.

Write tools shipped in slice 173, gated behind the HITL approval flow
per CLAUDE.md "AI-assist boundary" — see the write-tool table above.

## Security posture (slice 172 anti-criteria)

This server is deliberately small. The 13 P0 anti-criteria that
govern its behavior are documented in
[`docs/issues/172-mcp-server-foundation-read-tools.md`](../../docs/issues/172-mcp-server-foundation-read-tools.md);
the runtime-enforceable subset is summarized here so operators can
audit:

- **No CLI flag carries the bearer token.** Env var or file path only.
- **No `payload_json` is ever in a tool response.** The evidence list
  tool's typed wire shape omits the field, even when the platform
  endpoint would carry one.
- **List tools cap at 500.** A `limit > 500` is a tool error.
- **HTTP 429 surfaces verbatim.** No silent retries; the LLM agent
  observes the `Retry-After` and backs off.
- **Goroutine-leak test under `-race`.** A 100-call loop must not
  grow the runtime's goroutine count by more than 10.

## Troubleshooting

`atlas-mcp: credential required: set ATLAS_API_KEY or pass --api-key-file ...`
: No key or token was found.

`the security-atlas API key was refused: ...`
: The key is revoked, expired or not a key for this server. Create a new one
in **Settings > AI assistants** and restart the assistant.

`atlas-mcp: init client: base url scheme must be http or https, got "..."`
: The base URL doesn't have a valid scheme. Set `ATLAS_BASE_URL` to
a full URL like `https://atlas.example.com`.

`{"error": "platform http 401", "platform_response": ..., ...}`
: With a fixed token, it has expired or been revoked; use an API key instead.

`{"error": "platform http 403", "platform_response": ..., ...}`
: The key's role does not allow that tool. See the role table in the guide.

`{"error": "platform http 429 (retry after Ns)", "platform_response": ..., ...}`
: The platform rate-limited the request. The LLM agent should observe
this and back off; restarting `atlas-mcp` does not help (the
bucket is per-credential, server-side).

`response body exceeds 1048576 bytes (P0 cap)`
: The platform endpoint returned more than 1 MiB. Surface to the
maintainer; this indicates the platform endpoint needs a
server-side cap (file as a slice-174 spillover).
