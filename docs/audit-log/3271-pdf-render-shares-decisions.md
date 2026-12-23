# 3271 decisions: fair shares of the PDF render queue

detection_tier_actual: manual_review
detection_tier_target: integration

The defect (no share per person or tenant) was found in review of #3259. A
second one turned up while building: a busy export never said "try again" in
the browser, because 5xx bodies are masked there.

- **A tenant's slot share is below the slot count, so 1 by default.** The
  criterion is that one tenant holds only part of the slots and another still
  gets its turn. With 2 slots that means a single-tenant install renders one
  PDF at a time even for two people. The server does not guess whether it is
  single-tenant: `ATLAS_ALLOW_MULTI_TENANT` gates creating tenants, not how
  many exist. The operator raises `ATLAS_PDF_RENDER_MAX_PER_TENANT`.
  The cost: on such an install the second slot is never used, so a colleague
  whose wait outlasts `ATLAS_PDF_RENDER_QUEUE_WAIT` gets a 503 while that slot
  sits idle.
- **Queue shares of 2 per person and 4 per tenant.** Enough for a double click
  or a few exports in a row. Over the share the refusal is immediate. The
  queue as a whole stays bounded by the queue wait only, as before.
- **A freed slot goes to the tenant, then person, served longest ago**, not to
  the oldest waiter, so a backlog does not go ahead of a newcomer. An entry is
  dropped once its owner holds nothing, so a newcomer counts as never served.
  So does a returning owner: two people who each export again as soon as they
  finish can stay ahead of someone with an older backlog, who may time out.
- **A person is `credstore.PrincipalOf`**: their sessions and the keys they
  issued share one limit; an unbound key or OAuth client is its own.
- **The identity is read from the request context inside the limiter**, so no
  export can forget to pass it. A context with no identity shares one bucket.
- **The busy message is web-side copy**, keyed on 503 with `Retry-After`. The
  platform's 5xx body stays masked (#2757). The two exports that open in a new
  tab (board pack, policy) get it as that tab's plain-text body.
