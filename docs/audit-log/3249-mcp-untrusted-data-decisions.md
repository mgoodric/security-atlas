# 3249 — MCP: mark tenant-written text as data

detection_tier_actual: manual_review
detection_tier_target: unit

## Decisions

| #   | Decision                                                                                                                            | Why                                                                                                                                                                                       |
| --- | ----------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| D1  | One `_untrusted_data` key on the whole result, added in `handleToolsCall`. No per-field wrapping.                                   | Values keep their shape, so clients still parse them and IDs can be passed to the next call. Raw passthrough rows are covered without listing their fields, and no tool can leave it out. |
| D2  | Write tools are marked too.                                                                                                         | Their replies echo proposal text, and `list_my_proposals` returns rejection reasons other people wrote.                                                                                   |
| D3  | A platform error body moves out of the error prose into `platform_response` in a marked object. It is kept, not dropped.            | Bodies can quote tenant records (the unknown-category refusal lists the organisation's slugs), and the assistant needs them to correct its call.                                          |
| D4  | The "ambiguous control" error lists UUIDs only.                                                                                     | Titles and bundle IDs are tenant text. `get_control` by UUID shows each candidate's title.                                                                                                |
| D5  | The guard drives `tools/call` for every tool in `AllWithWrites` and fails on a tool with no sample call or a result with no canary. | A new tool cannot be added without its marking being checked.                                                                                                                             |

## Known limits

- The notice is advice to the assistant. It does not stop one from following
  text in a record; human approval of writes remains the control.
- Errors other than a platform reply with a body are unmarked plain text. The
  guard (D5) checks a tool's own error text only for errors that a reply with
  two matching rows provokes, such as "ambiguous control". A tool that quoted
  tenant text in an error raised some other way would pass.
