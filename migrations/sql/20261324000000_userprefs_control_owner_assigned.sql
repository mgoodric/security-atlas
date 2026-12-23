-- #3231: the control.owner_assigned notification gets a per-kind opt-out, so
-- the preference event CHECK admits control_owner_assigned. Kept in step with
-- userprefs.Events. The module CHECK on hint dismissals admits the
-- notifications help module, in step with userprefs.HintModules. Reversible
-- via the .down.sql.

ALTER TABLE user_notification_preferences
    DROP CONSTRAINT IF EXISTS user_notification_preferences_event_check;

ALTER TABLE user_notification_preferences
    ADD CONSTRAINT user_notification_preferences_event_check
    CHECK (event IN (
        'audit_period_assignment',
        'policy_ack_due',
        'risk_review_overdue',
        'control_drift',
        'audit_note_reply',
        'evidence_staleness',
        'control_owner_assigned'
    ));

ALTER TABLE user_onboarding_hint_dismissals
    DROP CONSTRAINT IF EXISTS user_onboarding_hint_dismissals_module_check;

ALTER TABLE user_onboarding_hint_dismissals
    ADD CONSTRAINT user_onboarding_hint_dismissals_module_check
    CHECK (module IN (
        'controls',
        'settings',
        'admin',
        'admin-users',
        'admin-api-keys',
        'admin-sso',
        'admin-features',
        'admin-tenants',
        'admin-super-admins',
        'admin-demo',
        'audits',
        'framework-scopes',
        'board-packs',
        'csf',
        'vendor-claims',
        'policies',
        'vendors',
        'personnel-security',
        'questionnaires',
        'scf-catalog',
        'evidence',
        'exceptions',
        'controls-checklist',
        'risks',
        'risks-hierarchy',
        'action-plans',
        'dashboard',
        'calendar',
        'metrics',
        'activity',
        'approvals',
        'audit-workspace',
        'requirements',
        'notifications'
    ));
