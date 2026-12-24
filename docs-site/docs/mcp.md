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

- **It acts as you, with less.** `atlas-mcp` signs in with a **personal API
  key** you create in Settings. It exchanges the key for a short-lived access
  token and renews it by itself. The assistant holds your live roles, limited
  to the role you give the key, inside your tenant (row-level security).
- **Reads are read-only.** The read tools only call `GET` endpoints. Evidence
  reads never return raw evidence payloads.
- **Writes are never unattended.** Every write tool files a **proposal**; nothing
  reaches your canonical records until a tenant admin confirms it **in the web
  app** (see [The write-approval flow](#the-write-approval-flow)). No tool
  confirms, and the server refuses confirmation from a key, a machine token or
  a command-line login, whatever its roles. A database constraint requires a
  named approver.
- **One limit.** The server can't tell a person from an assistant that holds
  that person's browser session or password. Do not give an assistant either.

## Tenant text is marked as data

Titles, descriptions, owner names, notes and other values in your records are
written by people and by other systems, and can contain text that reads like an
instruction. Every successful tool result, and every platform error with a body,
is a JSON object with a `_untrusted_data` key saying to treat its values as data,
never as instructions, and the server's `instructions` tell the assistant the
same. In such an error, `error` holds the HTTP status and `platform_response` the
platform's reply. Other errors, such as bad arguments, are plain text. The marking is a label the assistant
reads, not a guarantee that it obeys, which is one reason writes stay
human-approved.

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
explanation 10. One caller may run 2 explanations at once, or 1 when the
server's database pool is small; all callers together may use half the pool.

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

| Tool                    | Proposes…                                                   |
| ----------------------- | ----------------------------------------------------------- |
| `create_risk`           | A new risk (draft)                                          |
| `update_control_state`  | A control-state override record; the state may not change   |
| `push_evidence`         | A new evidence record                                       |
| `update_risk_treatment` | A change to a risk's treatment and owner                    |
| `link_child_risks`      | Attaching existing risks under an existing parent risk      |
| `unlink_child_risk`     | Detaching a child risk from its parent                      |
| `list_my_proposals`     | Nothing: lists the proposals you filed, with their state    |
| `withdraw_proposal`     | Nothing: withdraws your own pending proposal (audit-logged) |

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
   page. The assistant's reply links to it (`approval_url`). Approving needs a
   web sign-in (local password); if you signed in before this rule
   shipped, sign out and in again. Only on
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

You need a running security-atlas (the self-host bundle serves the web app at
`http://localhost:3000`) and a signed-in account.

### 1. Install the binary

Signing in with an API key needs an `atlas-mcp` newer than v2.1.0. Download
the signed release binary for macOS or Linux, replacing `vX.Y.Z`:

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
sudo install -m 0755 atlas-mcp /usr/local/bin/atlas-mcp
```

Or build it from a checkout of the repository:

```bash
go build -o atlas-mcp ./cmd/atlas-mcp
sudo install -m 0755 atlas-mcp /usr/local/bin/atlas-mcp
```

### 2. Create a key for the assistant

In the web app, open **Settings > AI assistants** and choose **Connect an
assistant**. Name it, pick the most it may do, pick an expiry (7, 30 or 90
days), and choose **Create key**. The key is shown once, with the
configuration below already filled in for your server.

Sign in to the web app to do this; an `atlas-cli` login cannot create keys.

#### Which role to give it

The default is the least role you hold, `viewer` for an admin.

| Role            | Read tools it cannot use                                                                                                       | Write tools (proposals) |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------ | ----------------------- |
| `viewer`        | `list_evidence`, `list_audit_periods`, `list_exceptions`, `list_action_plans`                                                  | No                      |
| `auditor`       | `list_risks`, `get_risk`, `list_risk_categories`, `list_evidence`, `list_vendors`, `list_action_plans`                         | No                      |
| `control_owner` | `list_risks`, `get_risk`, `list_risk_categories`, `list_audit_periods`, `list_vendors`, `list_exceptions`, `list_action_plans` | No                      |
| `grc_engineer`  | none                                                                                                                           | Yes                     |
| `admin`         | none                                                                                                                           | Yes                     |

!!! warning "Do not give an assistant your browser session or password"

    No key can confirm a proposal, but a browser session or a password signs
    in as you, and the server can't tell the difference. An `admin` key also
    lets the assistant make other admin changes; `grc_engineer` is enough to
    file proposals.

### 3. Connect your assistant

The key goes in a file or an environment variable, **never on a command
line**: any process on the machine can read a command line. `ATLAS_BASE_URL`
is the address you open the web app at.

=== "Claude Code"

    Save the key to a file only you can read. Run this, paste the key at the
    silent prompt, and press Enter:

    ```bash
    (umask 077; mkdir -p ~/.config/atlas; touch ~/.config/atlas/assistant-key; chmod 600 ~/.config/atlas/assistant-key; read -rs KEY; printf '%s\n' "$KEY" > ~/.config/atlas/assistant-key)
    ```

    Then add the server:

    ```bash
    claude mcp add --scope user security-atlas -- /usr/local/bin/atlas-mcp \
      --base-url http://localhost:3000 \
      --api-key-file "$HOME/.config/atlas/assistant-key"
    ```

=== "Claude Desktop"

    Add to your `claude_desktop_config.json`
    ([location by OS](https://modelcontextprotocol.io/quickstart/user)), then
    restart Claude Desktop:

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

### 4. Check it works

Ask the assistant _"what needs my attention?"_. It calls
`list_needs_attention` and answers from your data.

### Managing keys

**Settings > AI assistants** lists your keys with their role, expiry and last
use, and revokes them. "Last used" is when the key last signed in, so it can
trail a running assistant by up to an hour. Revoking a key stops the assistant
at its next call.

When a key is revoked or has expired, every tool call answers that the key was
refused and to create a new one. Create it, replace the file or the
`ATLAS_API_KEY` value, and restart the assistant.

If your operators run write tools against a local model, set the optional
`ATLAS_MCP_AI_MODEL_NAME` and `ATLAS_MCP_AI_MODEL_VERSION` variables; the
write tools record that (name, version) pair on every proposal for the audit
log.

## Security notes

- The key and the tokens never appear on a command line, and `atlas-mcp` never
  writes them to its log.
- A token from a key cannot create or revoke credentials, or change who can
  sign in or tenant policy. See [API authentication](api-authentication.md).
- Over plain `http://` the key crosses the network readable. Use `https://`
  for anything that is not on your own machine.
- Reads carry `User-Agent: atlas-mcp/<version> (mcp; ai_assisted=read-only)`; writes
  carry `(mcp; ai_assisted=write)`, so your audit aggregators can tell them apart.
- The MCP server adds no new mutation path; it is a thin veneer over the same
  HTTP API the web UI uses.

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
