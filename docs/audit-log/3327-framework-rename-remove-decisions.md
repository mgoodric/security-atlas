# #3327: rename or remove an uploaded framework

detection_tier_actual: none
detection_tier_target: none

## Refuse, don't hide

A framework in use can't be removed, and no "hide from lists" option is
offered. Hiding adds a state every place that lists frameworks would have to
honour (#3221 spread uploaded frameworks to many of them). A typo is fixed by
rename while unused; after that, uploading under the right name supersedes it.

## What counts as use

Controls (current, by `tested_under` slug), framework scopes, audit periods,
control imports, active custom mappings, board packs and board briefs.
Audit-period and SoA exports are downloads and follow from the first two.

Not use: saved views and URL filters (they fall back to "All" with a notice),
append-only audit logs (they keep their own copies), retired custom mappings
and posture targets (removed with the framework, and named in the
confirmation). A posture target has no delete, so counting it would make a
framework unremovable for good.

Version promotion history needs no check: promotion reads only bundled
versions.

Every board pack and brief lists all current frameworks, so one generated
after an upload blocks its removal permanently.

## Rename changes the slug too

Rename is allowed only while unused, so nothing refers to the slug. Changing
both removes the typo from lists that show the slug and keeps "upload under
the same name" finding the framework.

## Concurrency

One transaction holds the framework and its versions `FOR UPDATE`, then looks
for uses. Scopes, audit periods and control imports have a foreign key to the
version, so writing one waits on that lock. A control's `tested_under` slug and
a board report's version ids have no foreign key, so triggers take
`FOR KEY SHARE` on the same rows (migration 20261354000000). A control written
during a removal or rename is refused; a board report keeps its snapshot.
Custom mappings reference a requirement, not a version: the overlay delete
guard (20261237000000) refuses a removal that one slips into.

## Remap proposals

A remap proposal matters only while its mapping is active, and an active
mapping already blocks. Once the mapping is retired the proposal can't be
approved. Proposals and their decisions are removed with a retired mapping;
the mapping audit log keeps the mapping's own history.

## Names in an in-use answer

Only admins and GRC engineers reach these routes (OPA gives a bare approver
flag the grc_engineer role), and both read every record the answer names, so
names are not reduced to counts for anyone.
