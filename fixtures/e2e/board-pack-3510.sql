-- #3510 — a tenant of its own with one risk and one failing control in a scope
-- cell, so a generated board pack has a top risk and an open finding. Every
-- INSERT is ON CONFLICT DO NOTHING.

\set ON_ERROR_STOP on

INSERT INTO tenants (id, name, is_bootstrap_tenant)
VALUES ('00000000-0000-0000-0000-000000003510', 'Board pack names (e2e)', false)
ON CONFLICT DO NOTHING;

BEGIN;
SET LOCAL app.current_tenant = '00000000-0000-0000-0000-000000003510';

INSERT INTO controls (id, tenant_id, title, control_family, implementation_type, bundle_id)
VALUES ('35100000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000003510',
        'Quarterly access review', 'IAC', 'automated', 'e2e_board_pack_3510')
ON CONFLICT DO NOTHING;

INSERT INTO scope_cells (id, tenant_id, label, dimensions, dimensions_hash)
VALUES ('35100000-0000-4000-8000-000000000002', '00000000-0000-0000-0000-000000003510',
        'Production EU', '{"environment":"prod"}'::jsonb, 'e2e-board-pack-3510')
ON CONFLICT DO NOTHING;

INSERT INTO control_evaluations (
    id, tenant_id, control_id, scope_cell_id, eval_run_id, evaluated_at,
    result, freshness_status, evidence_count_in_window, trigger)
VALUES ('35100000-0000-4000-8000-000000000003', '00000000-0000-0000-0000-000000003510',
        '35100000-0000-4000-8000-000000000001', '35100000-0000-4000-8000-000000000002',
        '35100000-0000-4000-8000-000000000004', '2026-03-20T08:00:00Z',
        'fail', 'stale', 0, 'manual')
ON CONFLICT DO NOTHING;

INSERT INTO risks (id, tenant_id, title, description, category_id, treatment,
    inherent_score, residual_score)
VALUES ('35100000-0000-4000-8000-000000000005', '00000000-0000-0000-0000-000000003510',
        'Unrotated signing key', 'e2e risk',
        risk_category_id('00000000-0000-0000-0000-000000003510', 'operational'),
        'mitigate'::risk_treatment,
        '{"likelihood":3,"impact":4}'::jsonb, '{"score":12}'::jsonb)
ON CONFLICT DO NOTHING;

COMMIT;
