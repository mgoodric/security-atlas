# MCP server — assistant access to your program

security-atlas ships an **MCP (Model Context Protocol) server**, `atlas-mcp`, that
lets your security team query and update the program from an AI assistant —
[Claude Desktop](https://www.anthropic.com/claude), [Claude Code](https://docs.anthropic.com/en/docs/claude-code),
or any MCP-aware client — instead of clicking through the UI.

Once connected, the assistant can answer questions from your **live data**:

- _"What are my top risks in treatment right now?"_
- _"Which controls have stale or missing evidence?"_
- _"Show me the audit periods and which ones are frozen."_
- _"Draft a new risk for the unencrypted-backups finding"_ — filed as a proposal for a tenant admin to approve.

!!! warning "Status: experimental"

    The tool surface is in soak and its input/response shapes may still change.
    Pin your MCP client to a specific `atlas-mcp` version and re-check this page
    after upgrades. It is safe to use — reads are read-only and writes are
    human-approved (below) — but treat the exact schemas as unstable.

## How access and safety work

- **It uses your existing auth.** `atlas-mcp` authenticates with a normal atlas
  **bearer token**. The assistant sees exactly what that credential is allowed to
  see — the same tenant isolation (row-level security) and role checks as the web
  UI. Give the assistant a scoped, revocable token, not your most privileged one.
- **Reads are read-only.** The read tools only call `GET` endpoints. Evidence
  reads never return raw evidence payloads.
- **Writes are never unattended.** Every write tool files a **proposal**; nothing
  reaches your canonical records until a tenant admin confirms it (see
  [The write-approval flow](#the-write-approval-flow)). This is enforced by a
  database constraint, not just by convention — an AI cannot publish an
  audit-binding change on its own.

## What the assistant can do

### Read tools

| Tool                     | Answers questions like…                                                                                            |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------ |
| `list_controls`          | "What's failing?" "Which controls have stale evidence?" (filter by `state` or `freshness`)                         |
| `get_control`            | "Why is IAC-06 failing?" (by SCF code, your own control ID, bundle ID or UUID)                                     |
| `list_needs_attention`   | "What needs my attention?"                                                                                         |
| `list_risks`             | "What risks are in the mitigate treatment?" (filter by treatment)                                                  |
| `get_risk`               | "Show risk R-14 with its linked controls and residual score."                                                      |
| `list_risk_categories`   | "Which risk categories does my organisation use?" (the valid values for `create_risk` and the `list_risks` filter) |
| `list_evidence`          | "What evidence landed in the last 30 days?" (never raw payloads)                                                   |
| `list_audit_periods`     | "Which audit periods exist and which are frozen?"                                                                  |
| `list_policies`          | "List my policies and their acknowledgment state."                                                                 |
| `list_vendors`           | "Show my third-party vendors and their review cadence."                                                            |
| `list_exceptions`        | "What exceptions are active, and when do they expire?"                                                             |
| `list_action_plans`      | "What remediation (OSCAL POA&M) is still open?"                                                                    |
| `list_framework_posture` | "How does my program score against each framework?"                                                                |

List tools return up to 100 rows by default; pass `limit=N` (max 500) to
widen. There is no "return everything" option — a request over 500 is rejected.
`list_needs_attention` allows at most 100 and `list_evidence` returns at most 200
per call. A result that was cut short has `capped: true`; page on with `offset`
or `cursor`.

### Controls: state, freshness and why

`list_controls` returns each control's current state (the worst across its scope
cells), evidence freshness, when it was last evaluated, its owner and mapped
frameworks, failing first. A control that has never been evaluated has no state,
so it matches neither the `state` nor the `freshness` filter.

`get_control` adds, for one control:

- each scope cell's state;
- each evidence query's outcome. A query can fail although every record it read
  says `pass`;
- the evidence kinds with nothing inside the freshness window, or the date of the
  newest record when all of it is too old;
- the records the evaluation used, failures first, at most 50.

The stored state wins. `recomputed_result` is the result before any exception,
recomputed from the records as of the last evaluation, so the two can differ:
an exception is active (the state is `excepted`; `list_exceptions` shows which),
the control bundle changed since it was evaluated, or a record dated before the
evaluation was committed after it. A query that cannot be evaluated, or runs out
of time, has the result `error`. Each query has 5 seconds and the whole
explanation 10; one caller may run 2 explanations at once.

The records are listed only for admins, GRC engineers, approvers and control
owners. Viewers and auditors get the rest with `records_withheld: true`, as they
do not read a control's evidence outside an assigned audit period. A value that
matches no control, or more than one, is an error that says so.

`list_evidence` covers the last 30 days unless you pass `since`, so set it to see
the evidence behind a stale control.

`list_risks` leaves out roll-ups (risks with at least one child risk linked) by
default, so a parent and the children it summarises are not counted twice. Pass
`include_rollups=true` to list them too; each roll-up then carries
`child_count`.

### Write tools (human-approved)

| Tool                    | Proposes…                                                        |
| ----------------------- | ---------------------------------------------------------------- |
| `create_risk`           | A new risk (draft)                                               |
| `update_control_state`  | A control-state override (recorded as evidence)                  |
| `push_evidence`         | A new evidence record                                            |
| `update_risk_treatment` | A change to a risk's treatment and owner                         |
| `link_child_risks`      | Attaching existing risks under an existing parent risk           |
| `unlink_child_risk`     | Detaching a child risk from its parent                           |
| `confirm_write`         | **Tenant-admin-only** — approves a pending proposal, applying it |
| `list_my_proposals`     | Nothing: lists the proposals you filed, with their state         |
| `withdraw_proposal`     | Nothing: withdraws your own pending proposal (audit-logged)      |

To show a proposal, the platform runs it and rolls it back: the page lists what
would be stored, and approving refuses if the records have changed since.

A proposal takes only the fields its tool lists, spelled exactly, once each,
and none that would not be stored. A proposal is checked when it is filed.
Input that could not be applied is
refused with an error naming the field, and nothing is stored.

## The write-approval flow

1. The assistant calls a write tool (say `create_risk`). Instead of writing to
   your risk register, it files a **proposal** in the `mcp_write_proposals`
   table with `state = ai_proposed`, `ai_assisted = true`, `human_approved = false`.
2. Nothing is in your canonical data yet. A tenant admin finds the pending
   proposal in the web app under **Approvals**, where it counts in the sidebar
   badge. Its page says what would be created or changed (current beside
   proposed for an existing record), who the assistant was acting for, the
   model name and version, and when it was filed.
3. A tenant admin decides: **Approve** or **Reject** (with a reason) on that
   page, or the assistant calling `confirm_write` with the proposal ID. Only on
   approval does the platform apply the change, inside a single transaction. If
   applying fails, the reason is shown and the proposal stays pending. The
   decision is recorded in Activity.
4. A database CHECK constraint (`mcp_wp_ai_assist_invariant`) blocks any attempt
   to mark a proposal approved without recording who approved it. This is the
   database-level peer to the platform's [AI-assist boundary](https://github.com/mgoodric/security-atlas/blob/main/CLAUDE.md).

Each person may hold at most **5 pending proposals** at once, across all their
tokens (a credential that belongs to no user is counted by itself). A sixth is
refused until you withdraw one or a tenant admin approves or rejects one.

## Setup

### 1. Install the binary

Download the signed release binary for macOS or Linux:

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
  --certificate-identity-regexp 'https://github.com/mgoodric/security-atlas/\.github/workflows/release\.yml@.*' \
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

### 2. Get a bearer token

Use a scoped atlas API credential (see
[Tenant membership & credentials](tenant-membership.md)). Prefer a token limited
to what the assistant needs, and one you can revoke independently.

### 3. Provide the token — never on the command line

`atlas-mcp` reads the token from an environment variable or a file. **There is no
`--token=<value>` flag**, because command-line flags are visible to every process
on the host (`ps`), which would leak the token.

=== "Environment variable"

    ```bash
    export ATLAS_BEARER_TOKEN="<your-bearer-token>"
    export ATLAS_BASE_URL="https://atlas.example.com"   # defaults to http://localhost:8080
    atlas-mcp
    ```

=== "Token file"

    ```bash
    echo "$YOUR_BEARER_TOKEN" > ~/.config/atlas/mcp-token
    chmod 600 ~/.config/atlas/mcp-token
    atlas-mcp --token-file ~/.config/atlas/mcp-token --base-url https://atlas.example.com
    ```

The token is read once at startup; to rotate it, restart the client so it spawns a
fresh `atlas-mcp` subprocess.

If your operators run write tools against a local model, set the optional
`ATLAS_MCP_AI_MODEL_NAME` and `ATLAS_MCP_AI_MODEL_VERSION` variables — the write
tools record that (name, version) pair on every proposal for the audit log.

### 4. Connect your assistant

=== "Claude Desktop"

    Add to your `claude_desktop_config.json`
    ([location by OS](https://modelcontextprotocol.io/quickstart/user)):

    ```json
    {
      "mcpServers": {
        "security-atlas": {
          "command": "/usr/local/bin/atlas-mcp",
          "args": ["--base-url", "https://atlas.example.com"],
          "env": { "ATLAS_BEARER_TOKEN": "your-bearer-token-here" }
        }
      }
    }
    ```

=== "Claude Code"

    ```bash
    claude mcp add security-atlas /usr/local/bin/atlas-mcp \
      --env ATLAS_BEARER_TOKEN=your-bearer-token-here \
      --env ATLAS_BASE_URL=https://atlas.example.com
    ```

Restart the assistant. Ask it _"list my top risks"_ to confirm the connection.

## Security notes

- The token never appears on the command line (env or file only).
- Reads carry `User-Agent: atlas-mcp/<version> (mcp; ai_assisted=read-only)`; writes
  carry `(mcp; ai_assisted=write)`, so your audit aggregators can tell them apart.
- The MCP server holds no state and adds no new mutation path — it is a thin veneer
  over the same authenticated HTTP API the web UI uses.
- Because tokens grant real access, treat the assistant like any other client that
  holds a credential: scope it, rotate it, and revoke it when a teammate leaves.

## Ready-made skills

The repo ships a few optional [operator skills](https://github.com/mgoodric/security-atlas/tree/main/skills)
that turn recurring tasks into one command over these tools — a top-risk briefing,
a stale-evidence sweep, and an audit-readiness snapshot. They are read-only and
self-contained; see [`skills/README.md`](https://github.com/mgoodric/security-atlas/blob/main/skills/README.md)
for install steps.

## Reference

The developer-facing reference — exit codes, the exact per-call log envelope, and
the design rationale — lives in [`cmd/atlas-mcp/README.md`](https://github.com/mgoodric/security-atlas/blob/main/cmd/atlas-mcp/README.md)
and the decision logs for [slice 172 (server)](https://github.com/mgoodric/security-atlas/blob/main/docs/audit-log/172-mcp-server-decisions.md)
and [slice 173 (write tools)](https://github.com/mgoodric/security-atlas/blob/main/docs/audit-log/173-mcp-write-tools-decisions.md).
