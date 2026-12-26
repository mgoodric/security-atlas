# 3444 — approved board narrative in the board pack: decisions

- detection_tier_actual: none
- detection_tier_target: none

| #   | Decision                                                                                  | Why                                                                                                                                        |
| --- | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| D1  | A pack copies the approved sections when it is generated and never refreshes them         | The pack's other generated sections work this way, and publish freezes what was reviewed.                                                  |
| D2  | Publish answers 409 when a held section is no longer the approved text                    | Outdated text must not be published. The check takes a share lock on the approvals in the publish transaction.                             |
| D3  | A section approved after the pack was generated does not block publish                    | Nothing the pack holds is wrong. It appears in the next pack.                                                                              |
| D4  | The narrative is a list beside the pack's sections, not new section keys                  | New keys would make every stored pack fail the missing-section check, and pack sections can be overridden, which would edit approved text. |
| D5  | The leading `## <section title>` line is dropped from the copy; the pack prints the title | Keeps one heading per section on the page and in both exports. Any other first line is kept.                                               |
| D6  | Renders name the model and say a person approved; the approver is stored, not printed     | The narrative page shows the model. No rule asks the pack to name the approver.                                                            |
| D7  | With the risk module off, the risk posture narrative is left out                          | It reports the register the top risks section is left out for (#2175).                                                                     |
| D8  | The draft's exports carry no extra out-of-date note                                       | They are already labelled as a draft. The draft page names the section, and the docs say the exports can show earlier text.                |
