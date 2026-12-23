# #3362: the restore check needs CREATEDB

Reproduced on an external-mode Compose install and on a kind chart install, both
with a non-superuser `atlas_migrate`: `create ephemeral db: ERROR: permission
denied to create database (SQLSTATE 42501)`.

- detection_tier_actual: manual_review
- detection_tier_target: integration

The integration tier connects as a superuser locally and in CI, so it could not
see this. The self-host and kind jobs now assert a restore check as the roles the
installs really have.

## D1: CREATEDB on atlas_migrate

It lets the role create databases, and drop only those it owns. The role already
has `BYPASSRLS` and `CREATEROLE` and owns schema `public`, so it can already read
and destroy the data; what is new is that it can use disk for more databases.
Because it holds `CREATEROLE`, it could also give `CREATEDB` to a role it
administers (`atlas_app`).

Rejected:

- A separate role. It needs a second DSN and password in every install, and it
  would still need to read nothing and create databases, which is the same right.
- A schema instead of a database. The dump names tables and types without a
  schema and starts each with `DROP ... IF EXISTS ... CASCADE`. In the live
  database one wrong `search_path` would drop the real tables.

## D2: the script grants it only where it can

`01-roles.sql` also runs as `atlas_migrate` on every upgrade, and a role cannot
grant itself `CREATEDB`. An error there would stop the migrations of an existing
install for a right only the restore check uses, so it warns and continues. There
is no automatic path for existing installs: nothing in the bundle holds a
superuser connection after first boot. The failed restore check names the
statement instead.

## D3: the chart takes a claim, and does not create one

`atlas.backup.existingClaim` mounts a claim the operator made. Size, class,
access mode and lifetime stay theirs, and uninstalling the chart cannot delete
backups. It does not turn backups on, which `atlas.extraEnv` already does.

## D4: JSON columns are dumped as text

With `CREATEDB` granted, the check then failed replaying the dump: `null value in
column "subtopics" of relation "scf_anchors"`. A stored JSON `null` was decoded
to nil and written as SQL `NULL`. Every new install has such rows, so the check
could not pass anywhere. `json` and `jsonb` columns are now selected as text,
which also keeps numbers a `float64` would round. An artifact written before this
still fails its check; the next backup replaces it.
