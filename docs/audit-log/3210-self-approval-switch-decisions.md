# #3210 — Allow self-approval switch: build-time decisions

The approval rule is ADR 0024's and is unchanged.

## D1 — a general `GET /v1/tenants/{id}` read

Settings must show the stored value. The endpoint returns the tenant row
behind the same gates as `PATCH`, rather than adding a one-field endpoint
as #2201 did: the only reader is someone who may also write it.

## D2 — a `code` on the refusal

The web app branches on `code: "self_approval"`, not on message text. The
403 messages are unchanged.

## D3 — which refusals carry the code

Only ones the setting would lift and that are about the approver's own
work: requester is approver (scope, exception, policy) and approver wrote
or edited the draft (policy). Not carried: exception denial, a requester
recorded by session, a draft last edited by a machine credential, and any
role or not-a-person refusal. The setting does lift the machine-edited
refusal (`ErrEditorNotPerson`); it is left out because the approver is not
the requester there, so "a second person is needed" would be wrong.

## D4 — risk acceptance left out

It has the same rule but is not in the ticket's criteria, so its refusal
carries no code yet. Superseded by #3243, which adds it.

## Detection tier

Review found the switch drawn as "off" when the value was unread.

- detection_tier_actual: manual_review
- detection_tier_target: playwright
