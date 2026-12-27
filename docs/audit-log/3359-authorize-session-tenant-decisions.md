# 3359: `/oauth/authorize` reads the session under the resolved tenant

detection_tier_actual: manual_review
detection_tier_target: integration

The existing code-grant tests stubbed the session store or set the request
tenant themselves, so none ran the session read as the router does.

| Decision                                                                                               | Why                                                                                                                   |
| ------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------- |
| Set the tenant in the handler, for the one session read                                                | The route carries no credential, so the tenant middleware has nothing to lift. The user resolver sets its own tenant. |
| A client bound to a tenant gets a code for that tenant: that tenant, the roles there, no `super_admin` | The same shape as its `client_credentials` token.                                                                     |
| A device token carries `super_admin` when the approver's token does and the grant still exists         | Same rule for both flows.                                                                                             |
| Introspection reports `atlas:session_version` when non-zero                                            | It matches the claim, which is omitted at 0.                                                                          |
| The single-tenant test case injects the implicit-tenant resolver                                       | The test database holds many tenants.                                                                                 |
