# CLI reference

The release binary is **`security-atlas-cli`** (built from `cmd/atlas-cli`;
the server binary is `security-atlas`). Build it from source with:

```sh
go build -o ./bin/ ./cmd/atlas-cli
```

`just build-go` runs `go build ./...` as a compile check and writes no
binaries — build the target explicitly, or use `go run ./cmd/atlas-cli`.

## Global flags

Every subcommand that talks to a running platform accepts these:

| Flag                    | Env var                   | Notes                                                          |
| ----------------------- | ------------------------- | -------------------------------------------------------------- |
| `--endpoint`            | `SECURITY_ATLAS_ENDPOINT` | **gRPC** endpoint, e.g. `localhost:50051`                      |
| `--token`               | `SECURITY_ATLAS_TOKEN`    | Bearer token. See [Which token is used](#which-token-is-used). |
| `--insecure`            | —                         | Disable TLS. Loopback endpoints only.                          |
| `--allow-insecure-http` | —                         | Let REST commands use plain `http://` to any host. Unsafe.     |

`--insecure` is refused unless the endpoint's host is `localhost`, an address
in `127.0.0.0/8` (including `::ffff:127.0.0.1`), or `::1`. The host is parsed,
not prefix-matched, so `localhost.example.com` is refused too. The check is
literal and never consults DNS: a name that resolves to loopback, such as
`127.0.0.1.nip.io`, is refused, and so is the fully qualified `localhost.`.
Every connector applies the same rule to its own `--insecure`, on the
registry dial as well as the push path.

### Which token is used

A command that calls the HTTP API takes the first of these that is set:

1. `--token`
2. `SECURITY_ATLAS_TOKEN`
3. the sign-in saved by [`login`](#login), in `~/.config/atlas/credentials.json`

`features` and `policy import` read `ATLAS_ADMIN_TOKEN` before all three.
`controls upload --client-id` with `--client-secret` uses that OAuth client
instead.

The saved sign-in is used only when:

- **the command calls the HTTP API.** `evidence push` and the `credentials`
  commands use gRPC, which accepts API keys from `credentials issue`, not
  [personal API keys](api-authentication.md). `credentials issue
--reset-bootstrap` is the exception, because a signed-in reset goes over HTTP.
- **the target is the server that issued it.** The scheme, host and port of
  `--endpoint` (or `--http-endpoint`) must match the `--issuer` given to
  `login`. `localhost` and `127.0.0.1` count as different hosts. A redirect
  to another scheme, host or port is refused too.
- **it has not expired.** An expired sign-in stops the command with the
  `login` command to run again.
- **only you can read the file.** On macOS and Linux a file open to other
  users is refused until you `chmod 600` it.

A command that sends a request with the saved sign-in says so on stderr, with
the user, tenant and issuer, and `login` prints the same when it succeeds. The
issuer is shown as scheme, host and port only, so a password in the URL is not
printed. Stdout is unchanged.

### Plain `http://` for REST commands

The REST commands (`controls upload`, `controls import` and its subcommands
including `export`, `features`, `taxonomy`, `mappings`, `credentials
reset-bootstrap`, `policy import`, `login`, and the OAuth token request behind
`controls upload --client-id`) refuse to send to an `http://` URL whose host
is not loopback, by the same rule as `--insecure`. The refusal happens before
anything is sent, so the bearer, the client secret or the device-flow token
never crosses the wire in the clear. It applies to every redirect hop as
well, so an `https://` endpoint that redirects to a non-loopback `http://`
URL is refused at the redirect.

`https://` is unaffected, and so is `http://localhost:8080` for local
development. To send to a non-loopback `http://` URL anyway, for example
inside a private network you trust, pass `--allow-insecure-http`; the CLI
prints a warning on stderr every time it is set.

Commands that write directly to Postgres (`catalog`, `policy seed-stock`,
`demo`, `evidence verify`) take a `--dsn` / `--database-url` instead and read
`DATABASE_URL` or `DATABASE_URL_APP` from the environment (`evidence verify`
reads only `DATABASE_URL_APP`). The import
commands need the `atlas_migrate` role; the read/verify paths use `atlas_app`.

## Tenant flags

On a single-tenant install (the default) no command needs a tenant ID. The
tenant flags (`--tenant` on `credentials`, `evidence verify` and the `oauth`
client commands; `--tenant-id` on `policy seed-stock` and `oscal-export`) are
optional there:

- Commands that call the API default to the tenant of the credential in use:
  `--token`, `SECURITY_ATLAS_TOKEN` or the
  [saved sign-in](#which-token-is-used).
- Commands that connect straight to Postgres use the install's only tenant
  and print its name on stderr.

On a multi-tenant install, leaving the flag off is an error that lists every
tenant's ID, slug and name, so you never act on the wrong one by accident.
See [Tenant membership](tenant-membership.md) for opting in to multi-tenant.

## Command tree

| Command                                   | What it does                                                                       |
| ----------------------------------------- | ---------------------------------------------------------------------------------- |
| `evidence push`                           | Push one evidence record to the ledger                                             |
| `evidence verify`                         | Walk the ledger and re-check each record's stored hash                             |
| `credentials issue`                       | Issue an API key (bearer returned once)                                            |
| `credentials rotate` / `revoke` / `list`  | API-key lifecycle                                                                  |
| `catalog import-scf <path>`               | Import the SCF catalog (JSON or SCF `.xlsx`) into Postgres                         |
| `catalog import-crosswalk <path>`         | Import a framework→SCF crosswalk YAML (alias: `import-soc2`)                       |
| `catalog crosswalk-release <path>`        | Print the SCF release a crosswalk file declares (reads the file only; no database) |
| `catalog converge-crosswalks <dir>`       | Re-import each crosswalk YAML in `<dir>` already imported                          |
| `catalog refresh-freshness --tenant <id>` | Recompute one tenant's evidence freshness now                                      |
| `controls validate <path>`                | Validate a control bundle, or a folder of them, locally (no network call)          |
| `controls pin-scf-release <dir>`          | Add `scf_release` to bundles that name an SCF code without one (local)             |
| `controls test <bundle-dir>`              | Run a bundle's test cases against fixture evidence                                 |
| `controls upload <path>`                  | Upload a control bundle, or a folder of bundles, to the platform                   |
| `policy seed-stock`                       | Seed the 5 stock policies as draft rows for a tenant                               |
| `oscal-export`                            | Export the OSCAL audit-handoff bundle for a **frozen** period                      |
| `oscal sign` / `verify` / `config-check`  | Sign, verify, and inspect OSCAL bundle signing config                              |
| `features list` / `set <key> <on\|off>`   | Per-tenant feature-flag toggles (admin only)                                       |
| `bootstrap hash-password`                 | Read a password from stdin, print its argon2id hash                                |
| `oauth issue-client <name>`               | Issue an OAuth `client_credentials` identity bound to a tenant                     |
| `oauth bind-client <client_id>`           | Bind an existing OAuth client to a tenant                                          |
| `oauth grant-role <client_id> <role>`     | Give an OAuth client a role in its tenant                                          |
| `oauth revoke-role <client_id> <role>`    | Take a role from an OAuth client                                                   |
| `oauth unbound-rows [--purge]`            | List (or purge) rows left in the all-zeros tenant                                  |
| `oauth add-redirect-uri <id> <uri>`       | Register a redirect URI for an OAuth client                                        |
| `oauth migrate-api-key <api_key>`         | Issue an OAuth client mirroring a legacy API key                                   |
| `keys list` / `rotate` / `prune`          | JWT signing-key lifecycle                                                          |
| `login`                                   | Authenticate via OAuth device code (RFC 8628)                                      |
| `demo seed` / `teardown`                  | Demo-dataset management (requires `ATLAS_ENABLE_DEMO_SEED=true`)                   |
| `version`                                 | Print version, commit, and build metadata                                          |

Run `security-atlas-cli <command> --help` for the authoritative flag set —
the tables below cover the flags operators reach for most often.

## evidence

`evidence push` writes one record over gRPC. Required: `--kind`,
`--control` (except for a kind routed by evidence type, below), `--scope`,
`--observed-at`, `--result`, `--payload`, `--idempotency-key`, `--actor-id`.

```sh
security-atlas-cli evidence push \
  --kind access_review.completion.v1 \
  --control <control id> \
  --scope '{"environment":"prod"}' \
  --observed-at "$(date -u +%FT%TZ)" \
  --result pass \
  --payload @./access-review.json \
  --idempotency-key "review-$GITHUB_RUN_ID" \
  --actor-id "github-actions"
```

`--scope` is the scope predicate as JSON. `--payload` takes a JSON literal or
`@path/to/file.json`. `--result` is one of `pass | fail | na | inconclusive`.
`--control` takes the control's UUID or its bundle ID; a bundle ID links the
record to the tenant's active version of that bundle. Any other value is kept
as a free-form reference and does not link to a control.
The receipt's `linkedControlId` is the UUID of the control the record linked
to, and is absent when it linked to none. When `--control` is not a UUID and
the record did not link, the CLI also prints a warning on stderr, which is
usually a mistyped bundle ID. A bundle ID cannot be UUID-shaped: the push
reads a UUID as a control ID, so `controls upload` rejects such a bundle.

Connector kinds such as `github.repo_protection.v2` or
`osquery.host_posture.v1` are routed by evidence type: the record links to no
one control and reaches every control whose evidence queries declare its kind.
The full list is in `internal/evidence/routed`. For these kinds `--control` is
optional; a value you pass is kept as provenance only, `linkedControlId` is
always absent, and the CLI prints a note on stderr instead of the warning.
Optional: `--schema-version` (default `1.0.0`), `--actor-type` (default
`service_account`), `--session-id`, `--payload-uri`.

The gRPC endpoint accepts API keys only, not a UI session token; issue one
with `credentials issue`. [Push a first manual attestation](first-manual-attestation.md)
walks the whole path.

### Pushing a SAST scan with findings

No bundled connector emits `sast.scan_result.v1`; a CI job pushes each scan
itself. Three stock controls read the findings, from schema version 1.1.0
on (#2831); 1.2.0 adds a `cwe` list per finding (#2973):

| Control                              | Fails when the repository's latest scan…                                                                                                                                       |
| ------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `soc2_cc7_1_vulnerability_detection` | is 168 hours old or older, or has an unsuppressed `critical` finding                                                                                                           |
| `soc2_pi1_2_input_completeness`      | has an unsuppressed finding under `injection.sql`, `injection.command`, `deserialization.unsafe` or `input.schema_violation`, or one listing CWE-20, CWE-78, CWE-89 or CWE-502 |
| `soc2_pi1_3_processing_validity`     | has an unsuppressed finding under `authz.missing_check`, `authz.idor`, `authz.privilege_escalation` or `authz.broken_object_level`, or one listing CWE-269, CWE-639 or CWE-862 |

The payload names the `repository` and lists every finding, suppressed ones
included, as `rule_id`, `severity` (`critical`, `high`, `medium`, `low` or
`info`), `suppressed` and, at 1.2.0, `cwe`:

```json
{
  "tool": "semgrep",
  "tool_version": "1.90.0",
  "findings_count": 2,
  "repository": "acme/api",
  "report_uri": "https://ci.example.com/runs/1234/sarif",
  "findings": [
    {
      "rule_id": "python.lang.security.audit.formatted-sql-query",
      "severity": "high",
      "suppressed": false,
      "cwe": ["CWE-89"]
    },
    {
      "rule_id": "python.flask.debug-enabled",
      "severity": "low",
      "suppressed": true
    }
  ]
}
```

- **Rule ids or CWEs.** pi1_2 and pi1_3 select a finding by either one,
  matched exactly. Most SARIF producers tag a rule with its CWEs (CodeQL as
  `external/cwe/cwe-89`, Semgrep as `CWE-89: ...`); write each as `CWE-89`
  and no rule mapping is needed. Without CWEs, the CI job maps the rules
  you treat as SQL injection, IDOR and so on onto the platform rule ids.
  Any other finding is kept as sent and is read only by cc7_1, for its
  severity.
- **Severity.** Map the scanner's levels onto the five values. A SARIF
  `error` is not necessarily `critical`; decide which of your levels is.
- **Every finding.** Send the whole list for each scan: the latest scan of a
  repository replaces the earlier one. An empty `findings` array is a clean
  scan. A scan without `findings` (a 1.0.0 record) leaves all three
  controls inconclusive.
- **One push per scan.** `sast.scan_result.v1` is routed by evidence type
  (#2973): one push reaches all three controls, and `--control` is not
  needed. Before #2973 it was bound, and a scan was pushed once per
  control; a pipeline that still does that stores three identical scans,
  each read by all three controls, which gives the same verdict.
- **Size.** An inline payload is capped at 1 MiB, roughly ten thousand
  findings. Put the full report at `report_uri`.

```sh
security-atlas-cli evidence push \
  --kind sast.scan_result.v1 \
  --schema-version 1.2.0 \
  --scope '{"environment":"prod"}' \
  --observed-at "$(date -u +%FT%TZ)" \
  --result inconclusive \
  --payload @./scan-result.json \
  --idempotency-key "sast-$GITHUB_RUN_ID" \
  --actor-id "github-actions"
```

`--result` is still required, but these three controls ignore it and decide
on the findings.

`evidence verify` re-hashes the ledger and reports mismatches:

```sh
security-atlas-cli evidence verify                 # RLS-scoped, as atlas_app
security-atlas-cli evidence verify --all-tenants   # super-admin walk
```

Add `--page-size` to tune the keyset page size (default 1000).

## credentials

```sh
security-atlas-cli credentials issue \
  --scope '{"environment":"prod"}' --kinds sast.scan_result.v1 --ttl 720h
security-atlas-cli credentials issue --owner-roles viewer   # a read-only key
security-atlas-cli credentials list
security-atlas-cli credentials rotate --id <credential id>
security-atlas-cli credentials revoke --id <credential id>
```

The bearer is printed exactly once, at issue time. `--kinds` empty means all
evidence kinds; `--ttl` takes a Go duration (`24h`, `90m`) or whole days
(`30d`), and `--ttl 0` (the default) means no expiry. So does any zero
duration, such as `0d` or `0h`.

`--owner-roles` sets the role the key holds: one or more of `admin`,
`grc_engineer`, `control_owner`, `auditor` and `viewer`, comma-separated or
repeated (`--owner-roles auditor,viewer`). Free text derives no role, so the
CLI refuses any other name, and an empty value, with the list. Without the
flag the key is bare and holds `grc_engineer`. The server applies the same
mint guard as `POST /v1/admin/credentials`. The flag does not combine with
`--reset-bootstrap`.

These commands need an admin `--token`, and they act only in that
credential's tenant: a `--tenant` naming another tenant is refused, and
`rotate` or `revoke` of another tenant's key reports it as unknown.

`credentials rotate` refuses some keys. `credentials revoke` still accepts
them, except that it may report an expired key as unknown:

| Key                            | What to do instead                                                               |
| ------------------------------ | -------------------------------------------------------------------------------- |
| A calendar feed token          | Revoke it; its owner then chooses **Subscribe in calendar** on the Calendar page |
| A key owned by another user    | Revoke it and have a new key issued                                              |
| A personal API key, even yours | Revoke it and create another                                                     |
| An expired key                 | Have a new key issued; the old one already does not work, so needs no revoke     |

A rotate returns the new bearer, so rotating another user's key would let you
act as that user.

`credentials issue --reset-bootstrap --force` mints an admin key for API key
administration over gRPC. It does not sign in to the web app, and the HTTP API
refuses the key; a locked-out local account uses
[`users reset-password`](install.md#change-reset-or-recover-a-password) (from
release 3.0.0). See [First-time login](troubleshooting/first-login.md). The
command mints a tenant admin key that expires (24h by default, `--ttl` up to `168h`) and refuses `--scope` and `--kinds`; an admin's password or SSO sign-in revokes the key. An admin API key `--token` (such as `ATLAS_BOOTSTRAP_TOKEN`, single-tenant installs only) resets over gRPC at `--endpoint`; a super_admin JWT resets over HTTP at `--http-endpoint`.

## catalog

Both importers write directly to Postgres and need `DATABASE_URL` pointed at
the `atlas_migrate` role. Both are idempotent.

```sh
security-atlas-cli catalog import-scf ./scf-catalog.json
security-atlas-cli catalog import-crosswalk data/crosswalks/soc2-tsc-2017.yaml
```

`just import-scf <path>` and `just import-soc2 <path>` wrap these.

The JSON catalog's shape is documented in
[`docs/SELF_HOSTING.md`](https://github.com/mgoodric/security-atlas/blob/main/docs/SELF_HOSTING.md),
with `internal/api/scfimport/catalog.go` as the contract. Each control may
carry an optional `legacy_scf_id`, its code in the previous SCF release;
the anchor API returns it as `legacy_scf_id`.

After importing a new release, `import-scf` re-binds controls that are
still on the previous release's anchors. A control moves only when the new
anchor has the same code and the same title. Every other control is printed
as `control needs re-anchoring`, with a note saying where its concept went
(see the [upgrade guide](upgrade.md#4-verify-the-upgrade)).

`import-scf` also reads SCF's published Excel workbook directly, with no
conversion step. Download it from the
[SCF website](https://securecontrolsframework.com/) or the
[SCF GitHub repository](https://github.com/securecontrolsframework/securecontrolsframework),
which carries files such as `secure-controls-framework-scf-2026-3.xlsx`:

```sh
security-atlas-cli catalog import-scf ./secure-controls-framework-scf-2026-3.xlsx
```

It reads the `SCF <release>` sheet (`SCF #`, `SCF Control`, and the
`Secure Controls Framework (SCF) Control Description` column), the same sheet
`import-crosswalk` reads from that workbook. The release version comes from the
sheet name (`2026.3`); `--release-version` overrides it. The workbook carries
no release date; pass `--release-date YYYY-MM-DD` to record one. Family is the `SCF #`
prefix (`IAC` for `IAC-37`), as in the JSON catalog.

To import a full OSCAL catalog (NIST 800-53 and friends), use the separate
`atlas-oscal import-catalog` binary — see
[OSCAL catalog import](oscal-catalog-import.md).

## controls

Control-as-code bundle authoring:

```sh
security-atlas-cli controls validate ./bundles/my-control   # local, no network
security-atlas-cli controls test ./bundles/my-control       # add --json for a machine report
security-atlas-cli controls upload ./bundles/my-control
```

`controls upload` authenticates with `--token`, or with OAuth
`client_credentials` when you pass `--client-id` + `--client-secret`
(and optionally `--issuer`). Uploading takes the `admin` role; a client holds
it only after `oauth grant-role <client_id> admin`.

`controls validate` and `controls upload` also take a folder of bundles. A
directory with no `control.yaml` of its own is treated as a folder: every
directory directly under it that has a `control.yaml` is a bundle, taken in
name order, as `controls import export` writes them.

```sh
security-atlas-cli controls validate ./bundles
security-atlas-cli controls upload ./bundles
```

`validate` lists every bundle that names an SCF code without an
`scf_release`. `upload` continues past a bundle that fails (local validation
or the server), then prints `uploaded N, skipped N, failed N` and exits
non-zero if any bundle failed; the error names each failed bundle. `skipped`
counts non-hidden subdirectories with no `control.yaml`, and non-hidden broken
symlinks, each also printed as `<path>: skipped: broken symlink`. A symlink to
a bundle directory is followed and uploads as a bundle. A path that is itself
a bundle (or a `.tar.gz`) uploads as a single bundle and prints no summary.

### Pin an SCF release on existing bundles

```sh
security-atlas-cli controls pin-scf-release ./bundles --scf-release 2026.1 --dry-run
security-atlas-cli controls pin-scf-release ./bundles --scf-release 2026.1
```

For each bundle whose `scf_anchor_id` is an SCF code and which declares no
`scf_release`, inserts `scf_release: <label>` directly after the
`scf_anchor_id` line; the rest of the file stays byte-identical. An existing
`scf_release` is never overwritten, and a UUID anchor or `anchor_fit: none`
bundle is left alone. `--dry-run` writes nothing. It is idempotent and prints
`changed N, already pinned N, skipped N`. An empty `--scf-release` exits
non-zero. Local only: it uploads nothing. Each file is written atomically (temp file + rename, mode kept). An error midway stops the run; files already pinned stay pinned, and a re-run is safe: the pinned ones are reported as "already pinned".

A bundle with a code `scf_anchor_id` and `anchor_fit: none` is skipped and
named, but `validate` and `upload` still refuse it without an `scf_release`:
remove its `scf_anchor_id` or add the release by hand.

<!-- prettier-ignore-start -->
!!! warning "Pinning a non-stock control supersedes it"
    The next `controls upload` of a pinned non-stock bundle mints a new control
    id at version+1; see [the upgrade guide](upgrade-v1-to-v2.md#adding-scf_release-to-existing-content).
    Move its links to the new version with `controls carry-forward` (below).
<!-- prettier-ignore-end -->

### Carry a superseded control's links to its successor

```sh
security-atlas-cli controls carry-forward <old-control-id> --dry-run
security-atlas-cli controls carry-forward <old-control-id>
```

Calls `POST /v1/controls/{id}/carry-forward`; the credential must be a tenant
admin's. `<old-control-id>` is a superseded control. Every replacement (an
upload, choosing an anchor or "no fit", approving an SCF remap) reports
`links_left_behind`: the owner, risk and exception links still on any earlier
version, listed per version with the id to pass here. The control page shows the
same until they are carried forward. When more than one version is listed, run
them newest first, so the newest owner is the one kept. In one transaction it
re-points the control's owner, exception, risk, decision, action-plan, change
and personnel-checklist links to the bundle's current
version, copies its incident links (that table is insert-only, so the old rows
stay), and writes a `control_carry_forward_audit_log` row with the per-table
counts, and a history row on each risk link, exception and owner it moves.
A real run that moves an owner assignment needs a user credential, as
owner assignment does: with the bootstrap admin, an unbound key or an
OAuth client the server answers 403. `--dry-run` runs the same transaction and rolls it back, so the counts
it prints are the ones a real run would move. A link the current version already
holds, such as an owner it was assigned, is kept and the old row is left
behind. A second run moves nothing. It exits non-zero with HTTP 409 when
`<old-control-id>` is already the current version.

Evidence, evaluations, freshness, audit populations, frozen audit-period control
sets and policy links stay on the old control: evidence is an append-only
ledger. Walkthroughs stay too (their hash covers the control, so a moved one
would read as tampered), as do checklist items (immutable) and an action plan's
control link recorded under a frozen audit period. New evidence lands on the
current version automatically (#1910); history stays readable on the old one.

## features

```sh
security-atlas-cli features list
security-atlas-cli features set risk.enabled on --reason "enabling risk module"
```

These talk to the platform over HTTP, not gRPC — set `--http-endpoint` or
`ATLAS_HTTP_ENDPOINT` (default `http://localhost:8080`). `--reason` is
recorded in the feature-flag audit log.

## oauth

`oauth issue-client` and `oauth bind-client` connect straight to Postgres
through `DATABASE_URL`. Leave out `--tenant` and they read every tenant, so
use the BYPASSRLS `atlas_migrate` connection.

```sh
security-atlas-cli oauth issue-client ci-pipeline          # bound to your organisation
security-atlas-cli oauth issue-client cli-public --unbound # public device-flow client
security-atlas-cli oauth bind-client <client_id>           # bind an existing client
security-atlas-cli oauth grant-role <client_id> admin      # let it upload controls
```

A client cannot upload controls until `grant-role` gives it `admin`, or
`grc_engineer` for control sheets only. `revoke-role` takes a granted role
away, from a disabled client too. Both take effect on tokens already issued.
Neither narrows what a client may do on other routes.

An OAuth `client_credentials` client is **bound to a tenant**: its tokens act
in that tenant and its writes land there. `issue-client` binds the new client
to the install's only tenant unless you pass `--tenant`. A token from an
unbound client can still read, but every write is refused with
`403 tenant_unbound`, which names `bind-client` as the fix. Use `--unbound`
only for a public client used by the device-code or authorization-code flow,
where the token carries the signed-in user's tenant.

Upgrading binds every existing unbound client on a single-tenant install. On
a multi-tenant install nothing is bound for you; bind each client with
`security-atlas-cli oauth bind-client <client_id> --tenant <tenant id>`. A
client already bound to another tenant is refused: issue a new one. See
[Migrating from API keys to OAuth](migration/oauth.md) for auditing public clients after
the upgrade.

## keys

JWT signing-key lifecycle against the keystore directory (`--keystore`, env
`ATLAS_KEYSTORE_PATH`):

```sh
security-atlas-cli keys list
security-atlas-cli keys rotate            # new signing key; prior key kept for overlap
security-atlas-cli keys prune             # dry-run by default
security-atlas-cli keys prune --confirm --overlap 48h
```

`prune` will not remove anything without `--confirm`.

## users

`users reset-password --email <address>` sets the password of an existing
local account and ends its sessions, for when nobody can sign in to issue a
reset link. It reads the new password from the first line of stdin and
connects to Postgres directly (`--dsn` or `DATABASE_URL`, `atlas_migrate`
role). `--tenant-id` is needed only when the install has several tenants. See
[Change, reset or recover a password](install.md#change-reset-or-recover-a-password).

`users duplicate-emails` lists, per tenant, the accounts whose email addresses
differ only in letter case. It changes nothing and needs the same
`atlas_migrate` connection. See
[Duplicate email addresses](upgrade.md#duplicate-email-addresses).

## oscal

```sh
security-atlas-cli oscal config-check          # report the resolved signing mode
security-atlas-cli oscal sign ./bundle-dir
security-atlas-cli oscal verify ./bundle-dir --key <the operator's key>   # or --identity and --issuer
```

`oscal-export` is a separate top-level command; it refuses to run against a
period that has not been frozen and needs the `oscal-bridge` sidecar. The
Docker bundle's bridge is not reachable from the host; there, use the web
app's **Export OSCAL bundle** button. This command signs with a one-off key,
not `OSCAL_SIGNING_KEY`.

```sh
security-atlas-cli oscal-export \
  --period-id <frozen period uuid> \
  --out ./oscal-bundle/ \
  --bridge-addr 127.0.0.1:50070
```

Optional: `--org-name`, `--system-name`, `--system-description`,
`--requested-by`. `--dsn` defaults to `DATABASE_URL_APP`.

## demo

Gated behind `ATLAS_ENABLE_DEMO_SEED=true` — the exact lowercase string, and
nothing else, enables it. Teardown is destructive; see
[Configuration reference](configuration.md).

```sh
security-atlas-cli demo seed                 # your organisation, single-tenant install
security-atlas-cli demo teardown             # removes exactly what that seed added
security-atlas-cli demo seed --tenant-slug demo-acme --scale 1.0   # separate tenant
security-atlas-cli demo teardown --tenant-slug demo-acme
```

Without `--tenant-slug`, `seed` loads into the install's only tenant, and only
while it holds nothing beyond the stock bootstrap seed; otherwise it refuses.
With `--tenant-slug` it creates a separate demo tenant, which needs
`ATLAS_ALLOW_MULTI_TENANT=true` when a tenant already exists. See
`docs/getting-started/demo-seed.md`.

`--scale` accepts 0.1 to 5.0. Both read the BYPASSRLS DSN from
`--database-url` / `DATABASE_URL`; `seed` also uses `--app-database-url` /
`DATABASE_URL_APP` for the post-seed evaluation pass.

## login

Device-code sign-in (RFC 8628) for a human at a terminal:

```sh
security-atlas-cli login --issuer http://localhost:8080 --client-id <client id>
```

Reads `ATLAS_ISSUER` and `ATLAS_OAUTH_CLIENT_ID` when the flags are omitted.
`--timeout` bounds the wait for approval (default 15m).

`--issuer` is the atlas HTTP API (`http://localhost:8080` on a local
self-host install; a plain `http://` host other than loopback also needs
`--allow-insecure-http`). The CLI prints a link to the web app's approval
page. Open it, sign in if asked, and click **Approve** or **Deny**. The link
comes from [`ATLAS_PUBLIC_BASE_URL`](configuration.md#email-smtp-notification-channel).

### Getting the client ID

An operator registers one public client per install. On the self-host
bundle, from the repository root:

```sh
docker compose -f deploy/docker/docker-compose.yml run --rm \
  --entrypoint atlas-cli atlas-bootstrap oauth issue-client cli --unbound
```

The `client_id:` line of the output is the value for `--client-id`. The
device flow does not use the `client_secret:` line. Elsewhere, run
`security-atlas-cli oauth issue-client cli --unbound` with `DATABASE_URL`
set. `--unbound` is right here: the token carries the tenant of the person
who approves.

The token is saved to `~/.config/atlas/credentials.json` (mode `0600`).
Commands that call the HTTP API use it when no token is given; see
[Which token is used](#which-token-is-used). `login` replaces the file. If it
was a symlink, the link is replaced and its old target keeps the old token.

The sign-in lasts up to one hour and is separate from the browser session that
approved it: signing out of the web app does not end it. A password change or
reset does. To end it sooner, send its token to `POST /oauth/revoke`, with the
same token as the `Authorization: Bearer` header.
