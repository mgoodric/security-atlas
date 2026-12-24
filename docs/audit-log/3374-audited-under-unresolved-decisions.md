# 3374: audited-under unresolved references and focus after a retire

- detection_tier_actual: manual_review
- detection_tier_target: playwright

## D1. Uploaded frameworks already resolve

#3221 made both report queries read the organisation's own frameworks under
row-level security, so this change adds tests and no SQL. A reference resolves
in the framework's **current** version. A code that the newest version of an
uploaded framework dropped is listed as unresolved.

## D2. Unresolved references are CSV rows

The export is one table: every record has the header's columns, and a last
column `row_type` says `gap` or `unresolved`. A comment or footer line would
break strict CSV parsers, and a count column on gap rows says nothing when
there are no gaps. A consumer that counted every record as a gap must now
filter on `row_type`.

## D3. The card stays after the last mapping is retired

On a bundled framework the card used to disappear with its last mapping,
leaving focus nowhere. It now stays until the page is left, and focus goes to
its title.
