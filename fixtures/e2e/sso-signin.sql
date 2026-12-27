-- #3335 — Playwright seed for `web/e2e/sso-signin.spec.ts`: a tenant of the
-- spec's own, 00000000-0000-0000-0000-2755a0003335, with one admin member
-- (the spec configures SSO and files a proposal as them) and no SSO config. The spec saves a config pointing at its own made-up identity
-- provider and deletes it again when it is done.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-2755a0003335', 'SSO sign-in (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-2755a0003335';

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES ('44444444-4444-4444-4444-2755a0003335',
        '00000000-0000-0000-0000-2755a0003335',
        'sso-signin-admin-e2e@example.invalid', 'SSO Setup Admin E2E',
        'active', '', '')
ON CONFLICT (id) DO UPDATE SET status = 'active';

INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES ('00000000-0000-0000-0000-2755a0003335',
        '44444444-4444-4444-4444-2755a0003335', 'admin', 'e2e:sso-signin')
ON CONFLICT DO NOTHING;

DELETE FROM oidc_idp_configs
WHERE tenant_id = '00000000-0000-0000-0000-2755a0003335';

COMMIT;
