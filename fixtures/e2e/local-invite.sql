-- #3225 — Playwright e2e seed for `web/e2e/local-invite.spec.ts`: an admin
-- invites a second person, who signs in and approves a framework scope the
-- admin submitted.
--
-- A tenant of the spec's own, with Allow self-approval off and one admin.
-- The second person is created by the invite itself.
--
-- Every id is the spec's own, `3225` suffix. Reset: each run removes the
-- invites, the invited user (its credential and sessions cascade) and every
-- scope revision of the spec's framework version.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-000000003225', 'Local invite (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-000000003225';

UPDATE tenants
   SET allow_self_approval = false, local_invites_enabled = true
 WHERE id = '00000000-0000-0000-0000-000000003225';

INSERT INTO frameworks (id, tenant_id, slug, name, issuer, description)
VALUES (
    'e2e32250-0000-0000-0000-0000000f0001',
    NULL,
    'local-invite-e2e',
    'Local invite framework (e2e)',
    'e2e',
    '#3225 e2e synthetic framework for the local invite spec.'
)
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_versions (id, tenant_id, framework_id, version, effective_from, status)
VALUES
    ('e2e32250-0000-0000-0000-0000000f0002', NULL,
     'e2e32250-0000-0000-0000-0000000f0001', '3225-local-invite-e2e', '2026-01-01', 'current')
ON CONFLICT (id) DO NOTHING;

UPDATE frameworks
   SET latest_version_id = 'e2e32250-0000-0000-0000-0000000f0002'
 WHERE id = 'e2e32250-0000-0000-0000-0000000f0001';

INSERT INTO framework_requirements (id, framework_version_id, code, title, body)
VALUES
    ('e2e32250-0000-0000-0000-00000000b001', 'e2e32250-0000-0000-0000-0000000f0002',
     'INV-01', 'Local invite requirement', '')
ON CONFLICT (id) DO NOTHING;

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES
    ('44444444-4444-4444-4444-444444443225',
     '00000000-0000-0000-0000-000000003225',
     'inviter-3225-e2e@example.invalid',
     'Inviting Admin E2E',
     'active', '', '')
ON CONFLICT (id) DO UPDATE SET status = 'active';

DELETE FROM local_invites
 WHERE tenant_id = '00000000-0000-0000-0000-000000003225';
DELETE FROM users
 WHERE tenant_id = '00000000-0000-0000-0000-000000003225'
   AND id <> '44444444-4444-4444-4444-444444443225';
DELETE FROM user_roles
 WHERE tenant_id = '00000000-0000-0000-0000-000000003225';
INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES
    ('00000000-0000-0000-0000-000000003225', '44444444-4444-4444-4444-444444443225', 'admin', 'e2e:local-invite');

-- NOT ON CONFLICT: the reset that makes a re-run start with no scope.
DELETE FROM framework_scopes
 WHERE tenant_id = '00000000-0000-0000-0000-000000003225'
   AND framework_version_id = 'e2e32250-0000-0000-0000-0000000f0002';

COMMIT;
