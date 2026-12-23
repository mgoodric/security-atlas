-- #3210 — Playwright e2e seed for `web/e2e/self-approval-setting.spec.ts`:
-- a one-admin organisation turns Allow self-approval on from Settings.
--
-- A tenant of the spec's own (the #2433 spec needs the setting off), with
-- one active tenant admin, one grc_engineer who may not change the
-- setting, one member with no role that the spec signs in as a super
-- admin (#3243), one control to file an exception against and one synthetic
-- catalog framework version to scope. Every id is the spec's own, `3210`
-- suffix: `users.id` is global.
--
-- Reset: turns self-approval off, sets the gate policy to strict and deletes the spec's scope revisions.
-- The policy and exception the spec creates are titled per run and kept
-- (their audit logs are append-only).

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-000000003210', 'Self-approval setting (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-000000003210';

UPDATE tenants
   SET allow_self_approval = false,
       bundle_gate_mode = 'strict'
 WHERE id = '00000000-0000-0000-0000-000000003210';

INSERT INTO frameworks (id, tenant_id, slug, name, issuer, description)
VALUES (
    'e2e32100-0000-0000-0000-0000000f0001',
    NULL,
    'self-approval-setting-e2e',
    'Self-approval setting framework (e2e)',
    'e2e',
    '#3210 e2e synthetic framework for the self-approval setting spec.'
)
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_versions (id, tenant_id, framework_id, version, effective_from, status)
VALUES
    ('e2e32100-0000-0000-0000-0000000f0002', NULL,
     'e2e32100-0000-0000-0000-0000000f0001', '3210-self-approval-e2e', '2026-01-01', 'current')
ON CONFLICT (id) DO NOTHING;

UPDATE frameworks
   SET latest_version_id = 'e2e32100-0000-0000-0000-0000000f0002'
 WHERE id = 'e2e32100-0000-0000-0000-0000000f0001';

INSERT INTO framework_requirements (id, framework_version_id, code, title, body)
VALUES
    ('e2e32100-0000-0000-0000-00000000b001', 'e2e32100-0000-0000-0000-0000000f0002',
     'SELF-01', 'Self-approval setting requirement', '')
ON CONFLICT (id) DO NOTHING;

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES
    ('44444444-4444-4444-4444-444444443210',
     '00000000-0000-0000-0000-000000003210',
     'solo-admin-3210-e2e@example.invalid',
     'Solo Admin E2E',
     'active', '', ''),
    ('44444444-4444-4444-4444-444444443211',
     '00000000-0000-0000-0000-000000003210',
     'engineer-3210-e2e@example.invalid',
     'Engineer E2E',
     'active', '', ''),
    ('44444444-4444-4444-4444-444444443212',
     '00000000-0000-0000-0000-000000003210',
     'super-admin-3210-e2e@example.invalid',
     'Super Admin E2E',
     'active', '', '')
ON CONFLICT (id) DO UPDATE SET status = 'active';

DELETE FROM user_roles
 WHERE tenant_id = '00000000-0000-0000-0000-000000003210';
INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES
    ('00000000-0000-0000-0000-000000003210', '44444444-4444-4444-4444-444444443210', 'admin', 'e2e:self-approval-setting'),
    ('00000000-0000-0000-0000-000000003210', '44444444-4444-4444-4444-444444443211', 'grc_engineer', 'e2e:self-approval-setting');

INSERT INTO controls (
    id, tenant_id, title, control_family, implementation_type,
    lifecycle_state, bundle_id
)
VALUES
    ('00000000-0000-0000-0000-3210c000c001',
     '00000000-0000-0000-0000-000000003210',
     'Self-approval setting control (e2e)', 'access_control', 'manual_attested',
     'active', 'e2e-3210-control')
ON CONFLICT (id) DO NOTHING;

-- NOT ON CONFLICT: a re-run starts with no scope.
DELETE FROM framework_scopes
 WHERE tenant_id = '00000000-0000-0000-0000-000000003210'
   AND framework_version_id = 'e2e32100-0000-0000-0000-0000000f0002';

COMMIT;
