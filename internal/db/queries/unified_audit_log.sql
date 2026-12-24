-- Slice 124 — unified audit-log aggregation query.
--
-- One SQL statement: UNION ALL across the per-domain audit-log tables,
-- each projected to the canonical Entry shape
-- (occurred_at, actor_id, tenant_id, kind, target_type, target_id, action,
--  payload_json, subject_module),
-- with WHERE filters applied at each branch.
--
-- Slice 180 (2026-05-20): canonical projection extended with `subject_module`
-- — the per-row tag identifying which module (`core` / future `privacy` /
-- future others) owns the writing code path. Every UNION branch reads
-- `subject_module` from its base table directly (the column defaults to
-- `'core'` at the DB layer). Slice 180 does NOT change RLS behavior, the
-- nine source tables, the canonical Kind enum, or the cursor pagination
-- contract; the only wire-shape change is one additional column on every
-- returned row.
--
-- Slice 669 (2026-06-10): one new optional parameter
-- (`exclude_read_telemetry BOOLEAN`) gates a view-only deny predicate that
-- drops `decision`-kind rows whose `action = 'read'` — the high-volume
-- internal authz read-telemetry the app emits auditing its own GET reads
-- (`internal/authz/input.go` maps GET/HEAD/OPTIONS to action='read'). When
-- `true` (the slice 270 `/v1/activity/unified` default), the Activity feed
-- defaults to mutating/business events and the read-telemetry is hidden;
-- when `false` (the slice 124 admin endpoint default + the activity
-- endpoint's `?include_reads=true` opt-in) every row is returned and the
-- result set is identical to the pre-slice-669 shape. This is a VIEW
-- concern only — the underlying decision_audit_log ledger is unchanged
-- (canvas invariant #2: the append-only ledger stays complete; filtering
-- never deletes or stops recording). The predicate is conjunctive with all
-- other filters; it never widens visibility.
--
-- Slice 270 (2026-05-23): two new optional parameters
-- (`caller_is_privileged BOOLEAN` + `caller_user_id TEXT`) gate one extra
-- WHERE predicate that restricts non-privileged callers (viewer /
-- control_owner — slice 270 D1) to:
--   - tenant-public kinds (decision, evidence, exception, sample,
--     audit_period, aggregation_rule, walkthrough) — excludes feature_flag
--     (admin-only program-configuration events);
--   - PLUS me-rows whose `actor_id = caller_user_id` (the caller's own
--     self-audit trail).
-- When `caller_is_privileged = true` (slice 124 admin endpoint, plus the
-- slice 270 endpoint for privileged callers) the predicate short-circuits
-- and the result set is identical to the slice-180 shape.
-- The predicate is conjunctive with the user-controlled `actor_filter` and
-- `kind_filter_csv` parameters — a non-privileged caller passing
-- `?actor=<other-user-uuid>` cannot widen visibility (slice 270 P0-A5).
--
-- RLS-aware: the query runs under `tenancy.ApplyTenant` as `atlas_app`. Every
-- branch's source-table tenant_read policy fires; rows from other tenants are
-- silently filtered out at the source-table policy layer. The aggregator never
-- receives or accepts a tenant_id parameter — the implicit session context
-- is the only carrier of tenant identity (slice 124 anti-criterion P0-A5).
--
-- Pagination is cursor-based on (occurred_at, target_id, kind). The cursor is
-- opaque at the API layer; the handler base64-encodes a `{occurred_at, target_id, kind}`
-- tuple. Ordering is `occurred_at DESC, kind ASC, target_id ASC` so the cursor's
-- next-page condition is a single tuple comparison.
--
-- Filters:
--   from / to       — required RFC3339 window (handler enforces <= 90 days)
--   actor_filter    — optional exact match on actor_id
--   kind_filter     — optional comma-joined kinds; '' means "all kinds"
--   cursor_*        — optional opaque cursor tuple from a prior response
--
-- Limit:
--   limit_n is set to 1001 by the caller for a 1000-row page so the handler can
--   detect "more available" without an extra round-trip (slice-062 pattern).

-- name: ListUnifiedAuditLog :many
WITH unified AS (
    -- 1. decision_audit_log
    SELECT
        occurred_at,
        user_id        AS actor_id,
        tenant_id,
        'decision'::text AS kind,
        resource_type  AS target_type,
        resource_id    AS target_id,
        action,
        decision_id    AS row_id,
        subject_module,
        (to_jsonb(d) - 'tenant_id' - 'occurred_at' - 'user_id'
            - 'action' - 'resource_type' - 'resource_id'
            - 'subject_module')::jsonb AS payload_json
    FROM decision_audit_log d

    UNION ALL

    -- 2. evidence_audit_log (uses received_at + credential_id)
    SELECT
        received_at    AS occurred_at,
        credential_id  AS actor_id,
        tenant_id,
        'evidence'::text AS kind,
        'evidence_record'::text AS target_type,
        COALESCE(record_id::text, '') AS target_id,
        decision       AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(e) - 'tenant_id' - 'received_at' - 'credential_id'
            - 'decision' - 'record_id' - 'subject_module')::jsonb AS payload_json
    FROM evidence_audit_log e

    UNION ALL

    -- 3. exception_audit_log
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'exception'::text AS kind,
        'exception'::text AS target_type,
        exception_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(x) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'exception_id' - 'subject_module')::jsonb AS payload_json
    FROM exception_audit_log x

    UNION ALL

    -- 4. sample_audit_log
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'sample'::text AS kind,
        'audit_sample'::text AS target_type,
        COALESCE(sample_id::text, '') AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(s) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'sample_id' - 'subject_module')::jsonb AS payload_json
    FROM sample_audit_log s

    UNION ALL

    -- 5. audit_period_audit_log
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'audit_period'::text AS kind,
        'audit_period'::text AS target_type,
        audit_period_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(p) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'audit_period_id' - 'subject_module')::jsonb AS payload_json
    FROM audit_period_audit_log p

    UNION ALL

    -- 6. aggregation_rule_audit_log (uses created_at + event, not occurred_at + action)
    SELECT
        created_at     AS occurred_at,
        actor          AS actor_id,
        tenant_id,
        'aggregation_rule'::text AS kind,
        'aggregation_rule'::text AS target_type,
        rule_id::text  AS target_id,
        event          AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(r) - 'tenant_id' - 'created_at' - 'actor'
            - 'event' - 'rule_id' - 'subject_module')::jsonb AS payload_json
    FROM aggregation_rule_audit_log r

    UNION ALL

    -- 7. feature_flag_audit_log (synthesizes action since the underlying table only carries from/to booleans)
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'feature_flag'::text AS kind,
        'feature_flag'::text AS target_type,
        flag_key       AS target_id,
        CASE
            WHEN from_enabled = false AND to_enabled = true  THEN 'feature_flag.enable'
            WHEN from_enabled = true  AND to_enabled = false THEN 'feature_flag.disable'
            ELSE 'feature_flag.flip'
        END            AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(f) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'flag_key' - 'subject_module')::jsonb AS payload_json
    FROM feature_flag_audit_log f

    UNION ALL

    -- 8. me_audit_log
    SELECT
        occurred_at,
        user_id::text  AS actor_id,
        tenant_id,
        'me'::text AS kind,
        'user'::text AS target_type,
        user_id::text  AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(m) - 'tenant_id' - 'occurred_at' - 'user_id'
            - 'action' - 'subject_module')::jsonb AS payload_json
    FROM me_audit_log m

    UNION ALL

    -- 9. walkthrough_audit_log
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'walkthrough'::text AS kind,
        'walkthrough'::text AS target_type,
        walkthrough_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(w) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'walkthrough_id' - 'subject_module')::jsonb AS payload_json
    FROM walkthrough_audit_log w

    UNION ALL

    -- 10. framework_scope_workflow_log (issue #1786)
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'framework_scope'::text AS kind,
        'framework_scope'::text AS target_type,
        framework_scope_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(fs) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'framework_scope_id' - 'subject_module')::jsonb AS payload_json
    FROM framework_scope_workflow_log fs

    UNION ALL

    -- 11. taxonomy_audit_log (#1810)
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'taxonomy'::text AS kind,
        subject_kind   AS target_type,
        subject_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(tx) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'subject_id' - 'subject_kind' - 'subject_module')::jsonb AS payload_json
    FROM taxonomy_audit_log tx

    UNION ALL

    -- 12. fw_to_scf_overlay_edge_audit_log (#1797)
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'mapping_overlay'::text AS kind,
        'overlay_edge'::text AS target_type,
        overlay_edge_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(ov) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'overlay_edge_id' - 'subject_module')::jsonb AS payload_json
    FROM fw_to_scf_overlay_edge_audit_log ov

    UNION ALL

    -- 13. control_import_audit_log (#1782): import approvals, rejections
    -- and duplicates, one per staged row decided.
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'control_import'::text AS kind,
        'control_import_row'::text AS target_type,
        row_id::text   AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(ci) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'row_id' - 'subject_module')::jsonb AS payload_json
    FROM control_import_audit_log ci

    UNION ALL

    -- 14. risk_audit_log (#1954): a risk moved between org units or
    -- levels, moved onto another category, or its record fields edited.
    -- The action is the row's action_type (placement_changed,
    -- category_changed, fields_changed).
    --
    -- The payload names the changed fields and never carries their
    -- values: auditors and control owners read this log but are denied
    -- /v1/risks, and before_state / after_state hold titles,
    -- descriptions, scores and the treatment owner. The values stay on
    -- GET /v1/risks/{id}/audit-log, behind the risk read policy.
    SELECT
        created_at     AS occurred_at,
        actor          AS actor_id,
        tenant_id,
        'risk'::text   AS kind,
        'risk'::text   AS target_type,
        risk_id::text  AS target_id,
        action_type    AS action,
        id             AS row_id,
        subject_module,
        jsonb_build_object(
            'id', ra.id,
            -- The CASE keeps jsonb_object_keys off a non-object state,
            -- which would fail the whole query.
            'changed_fields', COALESCE(CASE WHEN jsonb_typeof(ra.after_state) = 'object' THEN (
                SELECT jsonb_agg(k ORDER BY k)
                FROM jsonb_object_keys(ra.after_state) AS k
                WHERE ra.before_state -> k IS DISTINCT FROM ra.after_state -> k
            ) END, '[]'::jsonb)
        ) AS payload_json
    FROM risk_audit_log ra

    UNION ALL

    -- 15. framework_posture_target_audit_log (#2136): a framework
    -- version's posture target set, before -> after.
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'posture_target'::text AS kind,
        'framework_version'::text AS target_type,
        framework_version_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(pt) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'framework_version_id' - 'subject_module')::jsonb AS payload_json
    FROM framework_posture_target_audit_log pt

    UNION ALL

    -- 16. member_module_access_audit_log (#2172): a member's module
    -- access set, before -> after (NULL = all modules).
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'module_access'::text AS kind,
        'user'::text AS target_type,
        user_id        AS target_id,
        'module_access.set'::text AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(ma) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'user_id' - 'subject_module')::jsonb AS payload_json
    FROM member_module_access_audit_log ma

    UNION ALL

    -- 17. vendor_audit_log (#2450): a vendor's owner changed. The payload
    -- holds the before and after owner (owner_user_id and the unlinked
    -- text); the payload gate shows it only to a caller who can read
    -- vendors.
    SELECT
        created_at     AS occurred_at,
        actor          AS actor_id,
        tenant_id,
        'vendor'::text AS kind,
        'vendor'::text AS target_type,
        vendor_id::text AS target_id,
        action_type    AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(va) - 'tenant_id' - 'created_at' - 'actor'
            - 'action_type' - 'vendor_id' - 'subject_module')::jsonb AS payload_json
    FROM vendor_audit_log va

    UNION ALL

    -- 18. control_carry_forward_audit_log (#3179): a superseded control's
    -- links were re-pointed to its successor. The table has no action
    -- column; every row is one carry-forward. The target is the superseded
    -- control; the payload holds the successor id and the per-table counts.
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'control_carry_forward'::text AS kind,
        'control'::text AS target_type,
        old_control_id::text AS target_id,
        'carry_forward'::text AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(cf) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'old_control_id' - 'subject_module')::jsonb AS payload_json
    FROM control_carry_forward_audit_log cf

    UNION ALL

    -- 19. control_anchor_choice_audit_log (#3215): a person mapped an
    -- unanchored control or confirmed no SCF control fits. The target is the
    -- version chosen on; the payload holds the new version id, fit and anchor.
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'control_anchor_choice'::text AS kind,
        'control'::text AS target_type,
        old_control_id::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(ac) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'old_control_id' - 'subject_module')::jsonb AS payload_json
    FROM control_anchor_choice_audit_log ac

    UNION ALL

    -- 20. framework_import_audit_log (#3219): an organisation's own
    -- framework or version added from a file, renamed or removed (#3327).
    SELECT
        occurred_at,
        actor          AS actor_id,
        tenant_id,
        'framework_import'::text AS kind,
        CASE WHEN framework_version_id IS NULL THEN 'framework' ELSE 'framework_version' END::text AS target_type,
        COALESCE(framework_version_id, framework_id)::text AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(fi) - 'tenant_id' - 'occurred_at' - 'actor'
            - 'action' - 'framework_version_id' - 'subject_module')::jsonb AS payload_json
    FROM framework_import_audit_log fi

    UNION ALL

    -- 21. scim_audit_log (#3412): a user changed by the identity provider
    -- over SCIM. The writer is a SCIM credential, neither a user nor an
    -- API key, so the actor is the machine actor `system:scim` and the
    -- credential id stays in the payload.
    SELECT
        occurred_at,
        'system:scim'::text AS actor_id,
        tenant_id,
        'scim'::text   AS kind,
        'user'::text   AS target_type,
        COALESCE(target_user_id::text, '') AS target_id,
        action,
        id             AS row_id,
        subject_module,
        (to_jsonb(sc) - 'tenant_id' - 'occurred_at'
            - 'action' - 'target_user_id' - 'subject_module')::jsonb AS payload_json
    FROM scim_audit_log sc

    UNION ALL

    -- 22. group_role_audit_log (#3412): a role granted or revoked by an
    -- IdP group mapping. The table records no person, so the actor is the
    -- machine actor `system:group-mapping`; role, source and group are in
    -- the payload.
    SELECT
        occurred_at,
        'system:group-mapping'::text AS actor_id,
        tenant_id,
        'group_role'::text AS kind,
        'user'::text   AS target_type,
        user_id        AS target_id,
        change         AS action,
        id             AS row_id,
        subject_module,
        (to_jsonb(gr) - 'tenant_id' - 'occurred_at'
            - 'change' - 'user_id' - 'subject_module')::jsonb AS payload_json
    FROM group_role_audit_log gr
)
-- Slice 129 — LEFT JOIN onto users to resolve human-readable actor_name.
--
-- The JOIN is guarded two ways:
--   1. ON u.tenant_id = unified.tenant_id  — defense-in-depth tenant scope on
--      the JOIN itself, on top of the users-table RLS policy. RLS is the
--      load-bearing contract (atlas_app role); the explicit predicate is a
--      second leg so an accidental ROLE elevation cannot leak cross-tenant
--      names through this query.
--   2. unified.actor_id matches a UUID literal — many actor_id values are NOT
--      UUIDs (evidence kind uses credential_id like 'key_foo'; me kind uses
--      user_id::text which IS a UUID; system actors use 'seeder' etc.).
--      Casting a non-UUID string to ::uuid raises an error inside Postgres,
--      so the JOIN predicate first rejects non-UUID actor_ids via a regex.
--
-- Rows whose actor_id does not resolve to a users row emit actor_name=NULL
-- (the wire shape tolerates null — bootstrap-key + credential-only callers
-- have no users row).
SELECT
    unified.occurred_at,
    unified.actor_id,
    unified.tenant_id,
    unified.kind,
    unified.target_type,
    unified.target_id,
    unified.action,
    unified.row_id,
    unified.subject_module,
    unified.payload_json,
    u.display_name AS actor_name
FROM unified
LEFT JOIN users u
  ON u.tenant_id = unified.tenant_id
 -- Slice 124 + 129 + 135: short-circuit the UUID cast so non-UUID
 -- actor_ids (system actors like 'seeder', credential ids like
 -- 'key_foo') don't raise `invalid input syntax for type uuid` when
 -- the planner reorders the JOIN predicates. The regex guard alone
 -- is not enough — Postgres' optimizer can hoist the `::uuid` cast
 -- above the regex check in some plans. Wrapping the cast in a CASE
 -- expression that returns NULL on non-UUID input keeps the JOIN
 -- side a single safe expression the planner cannot split.
 AND u.id = CASE
                WHEN unified.actor_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                THEN unified.actor_id::uuid
                ELSE NULL
            END
WHERE unified.occurred_at >= sqlc.arg('from_ts')::timestamptz
  AND unified.occurred_at <  sqlc.arg('to_ts')::timestamptz
  AND (sqlc.arg('actor_filter')::text = '' OR unified.actor_id = sqlc.arg('actor_filter')::text)
  AND (sqlc.arg('kind_filter_csv')::text = ''
       OR unified.kind = ANY(string_to_array(sqlc.arg('kind_filter_csv')::text, ',')))
  -- Slice 270 — non-privileged row-visibility filter. When
  -- `caller_is_privileged = true` (slice 124 admin endpoint + slice 270
  -- endpoint for admin/auditor/grc_engineer callers) the predicate
  -- short-circuits and visibility is unchanged. When false (viewer /
  -- control_owner reaching the slice 270 endpoint), feature_flag rows
  -- are hidden unconditionally and me-rows are restricted to the
  -- caller's own. The predicate is conjunctive with the user-controlled
  -- actor / kind filters (slice 270 P0-A5).
  AND (
      sqlc.arg('caller_is_privileged')::boolean = true
      OR (
          unified.kind <> 'feature_flag'
          -- #2172: a member's module access, like a module switch, is
          -- tenant administration.
          AND unified.kind <> 'module_access'
          -- #3412: provisioning and group-derived roles are tenant
          -- administration too.
          AND unified.kind NOT IN ('scim', 'group_role')
          AND (unified.kind <> 'me' OR unified.actor_id = sqlc.arg('caller_user_id')::text)
      )
  )
  -- Slice 669 — view-only read-telemetry deny predicate. When
  -- `exclude_read_telemetry = true` (the Activity-feed default), drop the
  -- high-volume `decision`/`read` rows so human-meaningful business events
  -- surface. When false (admin endpoint default + `?include_reads=true`
  -- opt-in) the predicate short-circuits and every row is returned. The
  -- underlying ledger is untouched — this is presentation only (canvas
  -- invariant #2). Security-relevant mutations (auth/role/tenant/exception
  -- writes) are NOT `decision`/`read` rows and are never hidden.
  AND (
      sqlc.arg('exclude_read_telemetry')::boolean = false
      OR NOT (unified.kind = 'decision' AND unified.action = 'read')
  )
  -- Cursor: occurred_at strictly less, OR same occurred_at and a strictly-greater
  -- (kind, row_id) tuple. row_id is the underlying audit-log row's UUID PK and
  -- is GUARANTEED unique per row across the UNION (because each base table's PK
  -- is independently unique and the kind discriminator separates branches).
  AND (sqlc.arg('cursor_ts')::timestamptz IS NULL
       OR unified.occurred_at < sqlc.arg('cursor_ts')::timestamptz
       OR (unified.occurred_at = sqlc.arg('cursor_ts')::timestamptz
           AND (unified.kind, unified.row_id::text) > (sqlc.arg('cursor_kind')::text, sqlc.arg('cursor_row_id')::text)))
ORDER BY unified.occurred_at DESC, unified.kind ASC, unified.row_id ASC
LIMIT sqlc.arg('limit_n')::integer;

-- name: ListUnifiedAuditMachineActors :many
-- #2414 — the machine and system actors (`system`, `system:<process>`,
-- `oauth_client:<id>`) that appear in the tenant's activity in a window,
-- for the Activity page's actor picker. A person or API key is listed
-- from /v1/people instead, so only these shapes are returned.
--
-- The branches mirror ListUnifiedAuditLog's sources, projected to
-- what the visibility rules read: the same window, the slice 270
-- non-privileged predicate and the slice 669 read-telemetry predicate.
-- `TestMachineActorsQueryMirrorsUnifiedLog` fails when a source is added
-- to one query and not the other.
--
-- The #2173 module filter runs here as well, before the cap (#2718), so
-- rows from a hidden module neither use up the cap nor mark the list
-- truncated, and an actor seen only in rows the caller may not see is not
-- listed. The handler passes the filter as arguments (moduleRouteFilter):
-- `hidden_kinds`, the kinds owned by a module the caller may not see, and
-- the featureflag route registry as three parallel arrays, each pattern
-- with its owner and whether the caller sees that owner. `resolved`
-- places a path the way featureflag.Resolve does: a `*` segment matches
-- one non-empty segment, the last literal also matches `<literal>:<verb>`,
-- and the most specific match wins (most segments, then most literals).
-- A path no pattern matches is shown; a tie between two owners is
-- hidden, as ModuleSet.Sees hides it. A decision is placed by its request
-- path when that resolves, else by `/v1/<target_type>`, as decisionRoute
-- does. `TestActivityActors_ModuleFilterMatchesGo` checks this against
-- entrySeen for every registry route.
--
-- Paths carry IDs, so a window holds thousands of distinct paths (#2789).
-- `keyed` collapses each path to a route key before matching: a segment
-- that equals no registry literal, and is no `<literal>:<verb>`, becomes
-- `*`. That segment matches a pattern's `*` and none of its literals, and
-- so does `*` itself (no literal is `*`), so a path and its key resolve
-- alike; only the distinct keys go through `matches`. Measurements:
-- docs/audit-log/2789-activity-actors-route-key-decisions.md.
--
-- RLS-aware, as ListUnifiedAuditLog: runs under tenancy.ApplyTenant as
-- atlas_app and takes no tenant parameter.
--
-- LIMIT 1001 is the handler's 1000-actor cap plus one (#2627): a 1001st
-- row is how the handler knows the window held more and sets `truncated`,
-- rather than dropping actors silently.
WITH unified AS (
    SELECT occurred_at, user_id AS actor_id, 'decision'::text AS kind,
           action, resource_type AS target_type, request_path
    FROM decision_audit_log
    UNION ALL
    SELECT received_at, credential_id, 'evidence', decision, '', ''
    FROM evidence_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'exception', action, '', ''
    FROM exception_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'sample', action, '', ''
    FROM sample_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'audit_period', action, '', ''
    FROM audit_period_audit_log
    UNION ALL
    SELECT created_at, actor, 'aggregation_rule', event, '', ''
    FROM aggregation_rule_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'feature_flag', '', '', ''
    FROM feature_flag_audit_log
    UNION ALL
    SELECT occurred_at, user_id::text, 'me', action, '', ''
    FROM me_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'walkthrough', action, '', ''
    FROM walkthrough_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'framework_scope', action, '', ''
    FROM framework_scope_workflow_log
    UNION ALL
    SELECT occurred_at, actor, 'taxonomy', action, '', ''
    FROM taxonomy_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'mapping_overlay', action, '', ''
    FROM fw_to_scf_overlay_edge_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'control_import', action, '', ''
    FROM control_import_audit_log
    UNION ALL
    SELECT created_at, actor, 'risk', action_type, '', ''
    FROM risk_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'posture_target', action, '', ''
    FROM framework_posture_target_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'module_access', '', '', ''
    FROM member_module_access_audit_log
    UNION ALL
    SELECT created_at, actor, 'vendor', action_type, '', ''
    FROM vendor_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'control_carry_forward', 'carry_forward', '', ''
    FROM control_carry_forward_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'control_anchor_choice', action, '', ''
    FROM control_anchor_choice_audit_log
    UNION ALL
    SELECT occurred_at, actor, 'framework_import', action, '', ''
    FROM framework_import_audit_log
    UNION ALL
    SELECT occurred_at, 'system:scim', 'scim', action, '', ''
    FROM scim_audit_log
    UNION ALL
    SELECT occurred_at, 'system:group-mapping', 'group_role', change, '', ''
    FROM group_role_audit_log
),
tuples AS (
    SELECT DISTINCT
        unified.actor_id::text     AS actor_id,
        unified.kind::text         AS kind,
        unified.target_type::text  AS target_type,
        unified.request_path::text AS request_path
    FROM unified
    WHERE unified.occurred_at >= sqlc.arg('from_ts')::timestamptz
      AND unified.occurred_at <  sqlc.arg('to_ts')::timestamptz
      AND (unified.actor_id = 'system'
           OR starts_with(unified.actor_id, 'system:')
           OR starts_with(unified.actor_id, 'oauth_client:'))
      AND (
          sqlc.arg('caller_is_privileged')::boolean = true
          OR (
              unified.kind <> 'feature_flag'
              AND unified.kind <> 'module_access'
              AND unified.kind NOT IN ('scim', 'group_role')
              AND unified.kind <> 'me'
          )
      )
      AND (
          sqlc.arg('exclude_read_telemetry')::boolean = false
          OR NOT (unified.kind = 'decision' AND unified.action = 'read')
      )
      AND NOT (unified.kind = ANY(sqlc.arg('hidden_kinds')::text[]))
),
patterns AS (
    SELECT string_to_array((sqlc.arg('route_patterns')::text[])[n], '/') AS segs,
           (sqlc.arg('route_owners')::text[])[n]                         AS owner,
           (sqlc.arg('route_visible')::boolean[])[n]                     AS visible
    FROM generate_subscripts(sqlc.arg('route_patterns')::text[], 1) AS n
),
paths AS (
    SELECT tuples.request_path AS path
    FROM tuples
    WHERE tuples.kind = 'decision' AND tuples.request_path <> ''
    UNION
    SELECT '/v1/' || tuples.target_type
    FROM tuples
    WHERE tuples.kind = 'decision' AND tuples.target_type <> ''
),
lits AS (
    SELECT coalesce(array_agg(DISTINCT seg), '{}'::text[]) AS segs
    FROM patterns, unnest(patterns.segs) AS seg
    WHERE seg <> '*'
),
keyed AS (
    SELECT paths.path,
           array_to_string(ARRAY(
               SELECT CASE
                   WHEN u.seg = ANY(lits.segs)
                     OR (strpos(u.seg, ':') > 0
                         AND EXISTS (SELECT 1 FROM unnest(lits.segs) AS l(seg)
                                     WHERE starts_with(u.seg, l.seg || ':')))
                   THEN u.seg
                   ELSE '*'
               END
               FROM unnest(string_to_array(paths.path, '/')) WITH ORDINALITY AS u(seg, ord)
               ORDER BY u.ord
           ), '/') AS route_key
    FROM paths
    CROSS JOIN lits
),
matches AS (
    SELECT keys.route_key, patterns.owner, patterns.visible,
           cardinality(patterns.segs) * 1000
             + cardinality(array_remove(patterns.segs, '*')) AS score
    FROM (SELECT DISTINCT keyed.route_key FROM keyed) AS keys
    CROSS JOIN LATERAL string_to_array(keys.route_key, '/') AS s
    CROSS JOIN patterns
    WHERE cardinality(s) >= cardinality(patterns.segs)
      AND NOT EXISTS (
          SELECT 1
          FROM generate_subscripts(patterns.segs, 1) AS i
          WHERE NOT CASE
              WHEN patterns.segs[i] = '*' THEN s[i] <> ''
              ELSE s[i] = patterns.segs[i]
                   OR (i = cardinality(patterns.segs)
                       AND starts_with(s[i], patterns.segs[i] || ':'))
          END
      )
),
resolved_keys AS (
    SELECT best.route_key,
           CASE WHEN count(DISTINCT best.owner) > 1 THEN 'ambiguous'
                WHEN bool_and(best.visible) THEN 'visible'
                ELSE 'hidden'
           END AS status
    FROM (
        SELECT matches.*, max(matches.score) OVER (PARTITION BY matches.route_key) AS top
        FROM matches
    ) AS best
    WHERE best.score = best.top
    GROUP BY best.route_key
),
resolved AS (
    SELECT keyed.path, resolved_keys.status
    FROM keyed
    JOIN resolved_keys ON resolved_keys.route_key = keyed.route_key
)
SELECT DISTINCT tuples.actor_id::text AS actor_id
FROM tuples
LEFT JOIN resolved AS by_path
       ON tuples.kind = 'decision' AND by_path.path = tuples.request_path
LEFT JOIN resolved AS by_type
       ON tuples.kind = 'decision' AND tuples.target_type <> ''
      AND by_type.path = '/v1/' || tuples.target_type
WHERE tuples.kind <> 'decision'
   OR CASE
          WHEN by_path.status IN ('visible', 'hidden') THEN by_path.status = 'visible'
          ELSE coalesce(by_type.status, 'visible') = 'visible'
      END
ORDER BY 1
LIMIT 1001;
