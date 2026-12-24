-- #3344 — Playwright e2e seed for `web/e2e/own-control-id.spec.ts`.
--
-- Builds on fixtures/walkthroughs/00-seed.sql (applied first by the
-- harness). Everything tenant-scoped is in a tenant of the spec's own, so
-- an own control ID here never changes how another spec's tenant reads.
--
--   * ...3344c01  current control, own ID ACME-21, manual_attested, anchored
--                 on OWNID-E2E-A1 (which requirement OWNID-01 maps to)
--   * ...3344c02  superseded version, own ID ACME-20
--   * ...3344c03, c04  two controls that share the own ID ACME-DUP
--
-- with an exception and a risk link on the superseded version, and one
-- evidence record on the current one. Re-runnable: ON CONFLICT DO NOTHING.

\set ON_ERROR_STOP on

BEGIN;

SELECT pg_advisory_xact_lock(hashtext('e2e-own-control-id'));

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-334400000001', 'Own control ID (e2e)', false)
ON CONFLICT DO NOTHING;

-- A synthetic framework, and the SCF spine when none is current (the same
-- ids controls-list.sql and org-mapping.sql seed, so they converge).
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
SELECT '33440000-0000-0000-0000-00000000a001', cur.id, 'OWNID-E2E-A1', 'IAC', 'Own ID e2e anchor', ''
FROM (
    SELECT fv.id FROM framework_versions fv JOIN frameworks f ON f.id = fv.framework_id
    WHERE f.slug = 'scf' AND fv.tenant_id IS NULL AND fv.status = 'current'
    ORDER BY fv.effective_from DESC NULLS LAST, fv.version DESC
    LIMIT 1
) AS cur
ON CONFLICT (id) DO NOTHING;

INSERT INTO frameworks (id, tenant_id, slug, name, issuer, description)
VALUES ('33440000-0000-0000-0000-0000000f0001', NULL, 'own-id-e2e',
        'Own ID e2e framework', 'e2e', '#3344 e2e synthetic framework.')
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_versions (id, tenant_id, framework_id, version, effective_from, status)
VALUES ('33440000-0000-0000-0000-0000000f0002', NULL,
        '33440000-0000-0000-0000-0000000f0001', '2026-own-id', '2026-01-01', 'current')
ON CONFLICT (id) DO NOTHING;

INSERT INTO framework_requirements (id, framework_version_id, code, title, body)
VALUES ('33440000-0000-0000-0000-00000000b001', '33440000-0000-0000-0000-0000000f0002',
        'OWNID-01', 'Access review', '')
ON CONFLICT (id) DO NOTHING;

INSERT INTO fw_to_scf_edges
    (id, framework_requirement_id, scf_anchor_id, relationship_type, strength, source_attribution, rationale)
VALUES ('33440000-0000-0000-0000-00000000e001', '33440000-0000-0000-0000-00000000b001',
        '33440000-0000-0000-0000-00000000a001', 'equal', 1.0, 'community_draft', '')
ON CONFLICT (id) DO NOTHING;

SET LOCAL app.current_tenant = '00000000-0000-0000-0000-334400000001';

INSERT INTO controls (
    id, tenant_id, scf_anchor_id, scf_id, title, description, control_family,
    implementation_type, owner_role, lifecycle_state, applicability_expr,
    bundle_id, freshness_class, external_refs
)
SELECT v.id::uuid, '00000000-0000-0000-0000-334400000001',
       CASE WHEN v.anchored THEN '33440000-0000-0000-0000-00000000a001'::uuid END,
       CASE WHEN v.anchored THEN 'OWNID-E2E-A1' END,
       v.title, '', 'Identity & Access Management', 'manual_attested',
       'security-engineering', 'active', '{"op":"true"}', v.bundle, 'quarterly',
       jsonb_build_array(jsonb_build_object('system', 'organisation', 'kind', 'reference', 'id', v.own))
FROM (VALUES
    ('33440000-0000-0000-0000-000000000c01', true,  'Own ID current control',    'own-id-current', 'ACME-21'),
    ('33440000-0000-0000-0000-000000000c02', false, 'Own ID superseded control', 'own-id-old',     'ACME-20'),
    ('33440000-0000-0000-0000-000000000c03', false, 'Own ID first twin',         'own-id-twin-a',  'ACME-DUP'),
    ('33440000-0000-0000-0000-000000000c04', false, 'Own ID second twin',        'own-id-twin-b',  'ACME-DUP')
) AS v (id, anchored, title, bundle, own)
ON CONFLICT DO NOTHING;

UPDATE controls SET superseded_by = '33440000-0000-0000-0000-000000000c01'
 WHERE id = '33440000-0000-0000-0000-000000000c02';

INSERT INTO exceptions (
    id, tenant_id, control_id, scope_cell_predicate, justification,
    requested_by, requested_at, expires_at, status
)
VALUES ('33440000-0000-0000-0000-0000000e0001', '00000000-0000-0000-0000-334400000001',
        '33440000-0000-0000-0000-000000000c02', '{}'::jsonb, 'Own ID e2e exception.',
        'test-requester', now() - interval '1 day', now() + interval '60 days', 'requested')
ON CONFLICT DO NOTHING;

INSERT INTO org_risk_categories (id, tenant_id, slug, name, is_default)
VALUES ('33440000-0000-0000-0000-0000000ca001', '00000000-0000-0000-0000-334400000001',
        'operational', 'Operational', true)
ON CONFLICT DO NOTHING;

INSERT INTO risks (id, tenant_id, title, description, category_id, treatment, inherent_score)
VALUES ('33440000-0000-0000-0000-00000000d001', '00000000-0000-0000-0000-334400000001',
        'Own ID e2e risk', '', '33440000-0000-0000-0000-0000000ca001', 'mitigate',
        '{"likelihood":2,"impact":3}'::jsonb)
ON CONFLICT DO NOTHING;

INSERT INTO risk_control_links (risk_id, control_id, tenant_id)
VALUES ('33440000-0000-0000-0000-00000000d001', '33440000-0000-0000-0000-000000000c02',
        '00000000-0000-0000-0000-334400000001')
ON CONFLICT DO NOTHING;

INSERT INTO evidence_records (
    id, tenant_id, control_id, control_ref, observed_at, provenance, result, payload, hash
)
VALUES ('33440000-0000-0000-0000-0000000f1001', '00000000-0000-0000-0000-334400000001',
        '33440000-0000-0000-0000-000000000c01', '33440000-0000-0000-0000-000000000c01',
        now() - interval '1 hour', '{"source":"e2e-fixture"}'::jsonb, 'pass', '{}'::jsonb,
        'sha256-own-id-e2e-01')
ON CONFLICT DO NOTHING;

-- The audit workspace opens only for an auditor assigned to a period.
INSERT INTO users (id, tenant_id, email, display_name, status, idp_issuer, idp_subject)
VALUES ('33440000-0000-0000-0000-0000000a0001', '00000000-0000-0000-0000-334400000001',
        'own-control-id-auditor@example.invalid', 'Own ID Auditor', 'active', '', '')
ON CONFLICT (id) DO UPDATE SET status = 'active';

INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES ('00000000-0000-0000-0000-334400000001', '33440000-0000-0000-0000-0000000a0001',
        'auditor', 'e2e:own-control-id')
ON CONFLICT DO NOTHING;

INSERT INTO audit_periods (
    id, tenant_id, name, framework_version_id, period_start, period_end, status, created_by
)
VALUES ('33440000-0000-0000-0000-00000000ab01', '00000000-0000-0000-0000-334400000001',
        'Own ID e2e period', '33440000-0000-0000-0000-0000000f0002',
        '2026-01-01', '2026-03-31', 'open', 'e2e:own-control-id')
ON CONFLICT (id) DO NOTHING;

INSERT INTO auditor_assignments (tenant_id, user_id, audit_period_id, granted_by)
VALUES ('00000000-0000-0000-0000-334400000001', '33440000-0000-0000-0000-0000000a0001',
        '33440000-0000-0000-0000-00000000ab01', 'e2e:own-control-id')
ON CONFLICT DO NOTHING;

COMMIT;
