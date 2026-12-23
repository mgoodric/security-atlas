# 3271 decisions: fair shares of the PDF render queue

detection_tier_actual: manual_review
detection_tier_target: integration

The defect (no share per person or tenant) was found in review of #3259. A
second one turned up while building: a busy export never said "try again" in
the browser, because 5xx bodies are masked there.

- **A tenant's slot share is below the slot count in the server, so 1 by
  default, and 2 in the self-host compose files.** The criterion is that one
  tenant holds only part of the slots and another still gets its turn. With 2
  slots that would leave a slot idle on a single-tenant install, which most
  compose installs are, and make a colleague wait for it. So both compose files
  set `ATLAS_PDF_RENDER_MAX_PER_TENANT=2` (overridable); a multi-tenant
  compose install sets 1. The server does not guess whether it is
  single-tenant: `ATLAS_ALLOW_MULTI_TENANT` gates creating tenants, not how
  many exist. Decided by the dispatcher of this ticket's session.
- **Queue shares of 2 per person and 4 per tenant.** Enough for a double click
  or a few exports in a row. Over the share the refusal is immediate. The
  queue as a whole stays bounded by the queue wait only, as before.
- **A freed slot goes to the tenant, then person, served longest ago**, not to
  the oldest waiter, so a backlog does not go ahead of a newcomer. The last
  turn is remembered for one queue wait after its owner goes idle. Without
  that (review of #3283), tenants that re-exported as soon as they finished
  counted as never served each time and could pass another over until it timed
  out. Longer history is not needed: nothing waits longer than the queue wait.
- **A person is `credstore.PrincipalOf`**: their sessions and the keys they
  issued share one limit; an unbound key or OAuth client is its own.
- **The identity is read from the request context inside the limiter**, so no
  export can forget to pass it. A context with no identity shares one bucket.
- **The busy message is web-side copy**, keyed on 503 with `Retry-After`. The
  platform's 5xx body stays masked (#2757). The two exports that open in a new
  tab (board pack, policy) get it as that tab's plain-text body. Changed by
  #3281: it is now keyed on any 503 or 504, and the questionnaire route answers
  with it too (`3281-pdf-cancel-decisions.md`).
