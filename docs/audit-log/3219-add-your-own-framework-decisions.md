# 3219 — add your own framework from CSV or XLSX

detection_tier_actual: integration
detection_tier_target: integration

Found while building: `GET /v1/requirements/{id}/anchors` and `/coverage`
read the requirement outside a tenant transaction, so an organisation's own
requirement would have read as not found to its owner. Both now read it under
the tenant.

| Decision            | Choice                                                                     | Why                                                                                                                                                           |
| ------------------- | -------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Private slug        | `org-` + the name                                                          | A later release can ship a bundled framework with any slug; some lookups prefer the tenant's row for a shared slug.                                           |
| Name clash          | Refused against bundled slugs, names and names without their parenthetical | "SOC 2" must not sit beside the bundled SOC 2 as a look-alike.                                                                                                |
| Correction          | A new version of the same framework; the old one becomes `legacy`          | ADR 0019 (`legacy` is its "superseded"). The global promote routes stay super_admin and catalog-only.                                                         |
| Frozen versions     | Requirements are inserted only in the transaction that creates a version   | `atlas_app` gains INSERT only, no UPDATE or DELETE. As with catalog versions (#3147 D3) no database trigger refuses a later insert; no product path does one. |
| Preview and confirm | Preview saves nothing; confirm re-sends the file with a preview digest     | No staging tables, and the server parses what it saves. The digest covers file, name, version and matched columns, so none can change between the two.        |
| Rejected rows       | Listed in the preview; confirm saves the accepted rows                     | The button states how many rows are left out.                                                                                                                 |
| Blank rows          | Counted, not listed                                                        | They carry nothing to fix.                                                                                                                                    |
| Issuer              | "Your organisation"                                                        | The column is required and the ticket asks for no issuer.                                                                                                     |
| Parser              | Its own, on `xlsxbound`                                                    | The control import parser drops empty CSV lines' row numbers and needs a description column; this one reports file line numbers and every row.                |
| Mappings            | No write path added                                                        | #3220 owns private mappings and their carry-forward. The overlay routes resolve catalog requirements only, so they don't accept these.                        |
| Help                | Folded into the requirement help page                                      | A new help module needs a migration for its hint allow-list.                                                                                                  |
| Tenant purge        | Classification unchanged                                                   | #3218 D2 asked the change granting writes to revisit it. Requirements stay the named exception; uploads never put a tenant version under a bundled framework. |
