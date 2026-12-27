-- #3519 — Playwright seed for `web/e2e/authorize-signin.spec.ts`: a tenant of
-- the spec's own, 00000000-0000-0000-0000-2755a0003519, with one admin member.
-- The spec makes the local account through the invite flow, registers its own
-- OAuth clients, and saves an SSO config pointing at its made-up identity
-- provider. Reset: each run removes the invites, the config and every user
-- but the admin.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-2755a0003519', 'App sign-in (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-2755a0003519';

UPDATE tenants SET local_invites_enabled = true
 WHERE id = '00000000-0000-0000-0000-2755a0003519';

DELETE FROM oidc_idp_configs
 WHERE tenant_id = '00000000-0000-0000-0000-2755a0003519';
DELETE FROM local_invites
 WHERE tenant_id = '00000000-0000-0000-0000-2755a0003519';
DELETE FROM users
 WHERE tenant_id = '00000000-0000-0000-0000-2755a0003519';

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES ('44444444-4444-4444-4444-2755a0003519',
        '00000000-0000-0000-0000-2755a0003519',
        'authorize-signin-admin-e2e@example.invalid', 'App Sign-in Admin E2E',
        'active', '', '');

DELETE FROM user_roles
 WHERE tenant_id = '00000000-0000-0000-0000-2755a0003519';
INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES ('00000000-0000-0000-0000-2755a0003519',
        '44444444-4444-4444-4444-2755a0003519', 'admin', 'e2e:authorize-signin');

COMMIT;
