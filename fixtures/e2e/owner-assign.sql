-- #3231 — Playwright e2e seed for `web/e2e/owner-assign.spec.ts`.
--
-- One tenant of the spec's own with one person in it: a control owner
-- outside the security team, who holds only the control_owner role. The
-- spec creates its control per run through the admin API, because the
-- attestation it records stays in the append-only ledger.

BEGIN;

INSERT INTO users (id, tenant_id, email, display_name, status)
VALUES (
    '00000000-0000-0000-0000-000000323101',
    '00000000-0000-0000-0000-000000003231',
    'owner-3231@example.invalid',
    'Robin Owner',
    'active'
)
ON CONFLICT DO NOTHING;

INSERT INTO user_roles (tenant_id, user_id, role, granted_by)
VALUES (
    '00000000-0000-0000-0000-000000003231',
    '00000000-0000-0000-0000-000000323101',
    'control_owner',
    'e2e-3231'
)
ON CONFLICT DO NOTHING;

COMMIT;
