# #3510 — names for the open findings of a board pack

- detection_tier_actual: none
- detection_tier_target: none

## Decisions

- **D1. Names are stored on the finding.** `control_name` and `scope_name` are
  resolved in the transaction that reads the findings and frozen in the pack
  content. No migration. Controls go through the #3444 `sourceName`.
- **D2. A pack without the names renders as it did.** Each render tests for the
  name, so earlier packs keep their ids, and their Markdown gains no list.
- **D3. Scope names.** The cell's label, else its `key=value` dimensions, as the
  web pages name a cell. A finding with no cell reads "Whole organization".
- **D4. A stored name is never empty**, since an empty one would fall back to
  ids: "Untitled control" or "Unnamed scope cell".
- **D5. The own ID stays in front of the title** and the record UUID that
  followed it (#3344) is gone. Two controls with the same own ID and title now
  read alike.
- **D6. `published_by` is unchanged.** The PDF cover prints it as sent. The web
  form takes a typed name.
