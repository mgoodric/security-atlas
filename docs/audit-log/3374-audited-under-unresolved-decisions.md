# 3374: audited-under unresolved references and focus after a retire

- detection_tier_actual: manual_review
- detection_tier_target: playwright

## D1. Uploaded frameworks already resolve

#3221 made both report queries read the organisation's own frameworks under
row-level security, so this change adds tests and no SQL. A reference resolves
in the framework's **current** version. A code that the newest version of an
uploaded framework dropped is listed as unresolved. When a bundled framework
and the organisation's own share a slug, the organisation's own wins (#3221),
if it has a current version.

## D2. Unresolved references are CSV rows

This replaces #2324 D4, which kept unresolved references out of the CSV and
signalled them by header only. The headers stay. The export is one table: every record has the header's columns, and a last
column `row_type` says `gap` or `unresolved`. A comment or footer line would
break strict CSV parsers, and a count column on gap rows says nothing when
there are no gaps. A consumer that counted every record as a gap must now
filter on `row_type`.

## D3. The card stays after the last mapping is retired

Focus uses `useFocusAfterRemoval` (#2682): the next mapping's Retire button,
then the previous one's, then the card's title, and only when focus was lost.
On a bundled framework the card used to disappear with its last mapping,
taking the title with it. It now stays until the page is left.
