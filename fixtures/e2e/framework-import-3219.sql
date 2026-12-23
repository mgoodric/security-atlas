-- #3219 — Playwright e2e seed for `web/e2e/framework-import-3219.spec.ts`.
--
-- Builds on fixtures/walkthroughs/00-seed.sql. The spec adds a framework on
-- every run, so it has a tenant of its own, holding one admin member.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-3219a0000001', 'Framework import (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-3219a0000001';

INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES ('44444444-4444-4444-4444-3219a0000101',
        '00000000-0000-0000-0000-3219a0000001',
        'framework-import-admin-e2e@example.invalid',
        'Framework Import Admin E2E',
        'active', '', '')
ON CONFLICT (id) DO UPDATE SET status = 'active';

INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES ('00000000-0000-0000-0000-3219a0000001',
        '44444444-4444-4444-4444-3219a0000101',
        'admin', 'e2e:framework-import-3219')
ON CONFLICT DO NOTHING;

COMMIT;
