-- #3329 — preconditions for the bundled-framework mapping test in
-- web/e2e/framework-import-3219.spec.ts: a synthetic bundled framework
-- (slug `bm-e2e`) with one unmapped requirement BM-01, and one anchor in the
-- current SCF release. The test loads a mapping and retires it, so it has a
-- framework of its own. The SCF spine is seeded as org-mapping.sql does.
-- Every INSERT is ON CONFLICT DO NOTHING.

\set ON_ERROR_STOP on

-- No conflict target: a concurrent insert can trip the unique name first.
INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-00000000d3a0', 'Demo Tenant', FALSE)
ON CONFLICT DO NOTHING;

BEGIN;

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
SELECT 'e2e33290-0000-0000-0000-00000000a001', fv.id, 'BM-E2E-A1', 'HRS',
       'Bundled mapping e2e anchor', ''
FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
WHERE f.slug = 'scf' AND fv.tenant_id IS NULL AND fv.status = 'current'
ORDER BY fv.effective_from DESC NULLS LAST, fv.version DESC
LIMIT 1
ON CONFLICT (id) DO NOTHING;

INSERT INTO frameworks (id, tenant_id, slug, name, issuer, description)
VALUES ('e2e33290-0000-0000-0000-0000000f0001', NULL, 'bm-e2e',
        'Bundled mapping e2e framework', 'e2e', '#3329 e2e synthetic framework.')
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_versions (id, tenant_id, framework_id, version, effective_from, status)
VALUES ('e2e33290-0000-0000-0000-0000000f0003', NULL,
        'e2e33290-0000-0000-0000-0000000f0001', '2026-bm-e2e', '2026-01-01', 'current')
ON CONFLICT (id) DO NOTHING;

UPDATE frameworks
   SET latest_version_id = 'e2e33290-0000-0000-0000-0000000f0003'
 WHERE id = 'e2e33290-0000-0000-0000-0000000f0001';

INSERT INTO framework_requirements (id, framework_version_id, code, title, body)
VALUES ('e2e33290-0000-0000-0000-00000000b001',
        'e2e33290-0000-0000-0000-0000000f0003', 'BM-01', 'Bundled mapping target', '')
ON CONFLICT (id) DO NOTHING;

COMMIT;
