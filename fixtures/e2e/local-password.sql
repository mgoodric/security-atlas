-- #3226 — Playwright e2e seed for `web/e2e/local-password.spec.ts`: a person
-- with a local password changes it, then an admin issues them a reset link.
--
-- A tenant of the spec's own with one admin and one SSO-only member. The
-- local account is created by the spec through the invite flow. Every id is
-- the spec's own, `3226` suffix. Reset: each run removes the invites and
-- every user but the two seeded here.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-000000003226', 'Local password (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-000000003226';

UPDATE tenants SET local_invites_enabled = true
 WHERE id = '00000000-0000-0000-0000-000000003226';

DELETE FROM local_invites
 WHERE tenant_id = '00000000-0000-0000-0000-000000003226';
DELETE FROM local_password_resets
 WHERE tenant_id = '00000000-0000-0000-0000-000000003226';
DELETE FROM users
 WHERE tenant_id = '00000000-0000-0000-0000-000000003226';

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES
    ('44444444-4444-4444-4444-444444443226',
     '00000000-0000-0000-0000-000000003226',
     'admin-3226-e2e@example.invalid', 'Password Admin E2E', 'active', '', ''),
    ('55555555-5555-5555-5555-555555553226',
     '00000000-0000-0000-0000-000000003226',
     'sso-only-3226-e2e@example.invalid', 'SSO Only E2E', 'active',
     'https://idp.example.invalid', 'sso-3226');

DELETE FROM user_roles
 WHERE tenant_id = '00000000-0000-0000-0000-000000003226';
INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES
    ('00000000-0000-0000-0000-000000003226', '44444444-4444-4444-4444-444444443226', 'admin', 'e2e:local-password'),
    ('00000000-0000-0000-0000-000000003226', '55555555-5555-5555-5555-555555553226', 'viewer', 'e2e:local-password');

COMMIT;
