# #3435 — follow-ups to renaming and removing uploaded frameworks

detection_tier_actual: manual_review
detection_tier_target: integration

The create-during-removal 500 was found by reading, in the review of #3404,
and then reproduced over HTTP for each path: a 23503 on the foreign key
to the version (scope, audit period, control import) or the requirement
(mapping).

## D1. The manifest side changes, not `Slugify`

`external_refs.system` now accepts what `Slugify` produces: letters and digits
of any script plus `_.-`, at most 204 runes (`org-` and a 200-rune name),
starting with a letter or digit, and equal to its own lower-case form.

Narrowing `Slugify` instead was rejected. An existing framework is found by
`Slugify(name)`, so a changed rule would strand stored slugs: a later version
upload would create a second framework, and controls naming the old slug would
point at it. It would also leave a name in a non-Latin script with no slug.

Every value the old pattern accepted is still accepted. Upper case is checked
with `strings.ToLower`, not `\p{Ll}`, which would refuse caseless scripts.

Look-alike letters of another script now pass, and a `tested_under` reference
using one shows up as unresolved in the audited-under report.

## D2. One recogniser, by constraint name

`frameworkimport.VersionGone` matches SQLSTATE 23503 on exactly four foreign
keys; any other violation stays a 500. A read before the write would not close
the race. No migration and no new lock.

## D3. The preview is asked again on each open

`gcTime: 0` did not drop the removal preview, because the query stays mounted
while the dialog is closed and the app's `staleTime` is a minute. After a
refusal, reopening showed the old list. The query now sets `staleTime: 0`.
