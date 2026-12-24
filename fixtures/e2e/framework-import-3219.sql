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

-- #3220 — the mapping test needs one SCF anchor in the current release. The CI
-- e2e database imports no SCF catalog, so when no release is current this
-- seeds the same synthetic one controls-list.sql and org-mapping.sql do (same
-- ids, so the fixtures converge in any order).
INSERT INTO frameworks (id, tenant_id, name, slug, issuer, description)
SELECT 'e2e74300-0000-0000-0000-0000000f0001', NULL, 'Secure Controls Framework', 'scf',
       'Secure Controls Framework Council',
       'Slice 743 e2e synthetic SCF spine — current version for the controls-list spec.'
WHERE NOT EXISTS (
    SELECT 1 FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
    WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.tenant_id IS NULL AND fv.status = 'current')
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_versions (id, tenant_id, framework_id, version, effective_from, status, oscal_catalog_uri)
SELECT 'e2e74300-0000-0000-0000-0000000f0002', NULL, 'e2e74300-0000-0000-0000-0000000f0001',
       '2026.1-e2e', '2026-01-01', 'current', 'urn:scf:e2e:2026.1'
WHERE NOT EXISTS (
    SELECT 1 FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
    WHERE f.slug = 'scf' AND f.tenant_id IS NULL AND fv.tenant_id IS NULL AND fv.status = 'current')
ON CONFLICT (id) DO NOTHING;

INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title, description)
SELECT '00000000-0000-0000-0000-3219a0000a01', fv.id, 'ZZ-3220', 'IAC', 'Mapping e2e anchor', ''
FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
WHERE f.slug = 'scf' AND fv.tenant_id IS NULL AND fv.status = 'current'
ORDER BY fv.effective_from DESC NULLS LAST, fv.version DESC
LIMIT 1
ON CONFLICT DO NOTHING;

-- #3374 — a second anchor, for a requirement with two mappings.
INSERT INTO scf_anchors (id, framework_version_id, scf_id, family, title, description)
SELECT '00000000-0000-0000-0000-3219a0000a02', fv.id, 'ZZ-3374', 'IAC', 'Second mapping e2e anchor', ''
FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
WHERE f.slug = 'scf' AND fv.tenant_id IS NULL AND fv.status = 'current'
ORDER BY fv.effective_from DESC NULLS LAST, fv.version DESC
LIMIT 1
ON CONFLICT DO NOTHING;
