-- name: UpsertFrameworkRequirement :one
-- Insert or update a framework_requirements row. Deterministic id derived
-- from (framework_version_id, code) so re-imports are idempotent without
-- relying on NULLs-distinct gotchas on the UNIQUE constraint.
-- points_of_focus (#1731) is the JSON array of SOC 2 points of focus rolled up
-- onto this criterion; '[]' for a requirement with none.
INSERT INTO framework_requirements (id, framework_version_id, code, title, body, points_of_focus)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE
SET title           = EXCLUDED.title,
    body            = EXCLUDED.body,
    points_of_focus = EXCLUDED.points_of_focus,
    updated_at      = now()
RETURNING *;

-- name: GetFrameworkRequirementByID :one
SELECT * FROM framework_requirements WHERE id = $1;

-- name: GetFrameworkRequirementByVersionAndCode :one
-- Lookup by natural key. Used by the importer to classify
-- Created/Updated/Unchanged and by the traversal handler for the
-- code-form path (e.g., resolve "CC6.6" against the current SOC 2 version).
SELECT * FROM framework_requirements
WHERE framework_version_id = $1 AND code = $2;

-- name: GetFrameworkRequirementByFrameworkSlugVersionCode :one
-- Resolve a colon-delimited requirement id like "soc2:2017:CC6.6" by
-- joining the framework + framework_version. tenant_id IS NULL constraint
-- restricts to the global catalog.
SELECT fr.*
FROM framework_requirements fr
JOIN framework_versions fv ON fv.id = fr.framework_version_id
JOIN frameworks f ON f.id = fv.framework_id
WHERE f.slug = $1 AND fv.version = $2 AND fr.code = $3 AND f.tenant_id IS NULL;

-- name: GetFrameworkRequirementByCurrentVersion :one
-- Same as above but uses the framework's "current" version. Convenience
-- query so callers can omit the version (e.g., "soc2::CC6.6").
SELECT fr.*
FROM framework_requirements fr
JOIN framework_versions fv ON fv.id = fr.framework_version_id
JOIN frameworks f ON f.id = fv.framework_id
WHERE f.slug = $1 AND fv.status = 'current' AND fr.code = $2 AND f.tenant_id IS NULL;

-- name: ListFrameworkRequirementsForVersion :many
SELECT *
FROM framework_requirements
WHERE framework_version_id = $1
ORDER BY code;

-- name: CountFrameworkRequirementsForVersion :one
SELECT count(*) FROM framework_requirements WHERE framework_version_id = $1;

-- name: UpdateFrameworkVersionRequirementCount :exec
-- Tally — the importer keeps framework_versions.requirement_count in sync
-- so dashboards can show "60 controls" without a count(*).
UPDATE framework_versions
SET requirement_count = $2
WHERE id = $1;

-- name: GetFwToScfEdge :one
-- Look up one edge by (requirement, anchor). Returns ErrNoRows when the
-- edge doesn't exist yet. Importer calls this first to classify
-- Created/Updated/Unchanged.
-- Retired edges (#1971) are excluded.
SELECT * FROM fw_to_scf_edges
WHERE framework_requirement_id = $1 AND scf_anchor_id = $2
  AND retired_at IS NULL;

-- name: GetFwToScfEdgeForUpdate :one
-- Row-lock one edge by (requirement, anchor) inside the import transaction.
-- The importer compares source_attribution precedence before it updates
-- (issue #1754); without the lock a concurrent weaker import that passed its
-- check against the old row would overwrite a just-committed scf_official
-- edge at READ COMMITTED. Same read-validate-write guard as
-- GetFwToScfEdgeTierForUpdate. Returns ErrNoRows when the edge doesn't exist.
-- Unlike every other reader it also returns a RETIRED edge (#1971): a
-- crosswalk that lists the pair again restores it (RestoreFwToScfEdge).
SELECT * FROM fw_to_scf_edges
WHERE framework_requirement_id = $1 AND scf_anchor_id = $2
FOR UPDATE;

-- name: InsertFwToScfEdge :one
INSERT INTO fw_to_scf_edges (
    id, framework_requirement_id, scf_anchor_id,
    relationship_type, strength, source_attribution, rationale,
    crosswalk_source
)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.narg(crosswalk_source))
RETURNING *;

-- name: UpdateFwToScfEdge :one
-- Update an existing edge in place. Importer decides whether to call this
-- based on a content-equality check.
UPDATE fw_to_scf_edges
SET relationship_type    = $2,
    strength             = $3,
    source_attribution   = $4,
    rationale            = $5,
    crosswalk_source     = sqlc.narg(crosswalk_source),
    updated_at           = now()
WHERE id = $1
RETURNING *;

-- name: ListFwToScfEdgesForVersionForUpdate :many
-- Every live catalog edge under one framework_version, row-locked, with the
-- requirement code and anchor scf_id for the import report. The crosswalk
-- importer reads this after its upsert pass to find edges the crosswalk no
-- longer lists (#1971): an SCF remap or a new SCF release moves a mapping to
-- another anchor row, and the edge on the old one would otherwise keep
-- counting as coverage. Already-retired edges are not returned.
SELECT
    e.id,
    e.framework_requirement_id,
    e.scf_anchor_id,
    fr.code AS requirement_code,
    a.scf_id,
    e.source_attribution,
    e.mapping_tier,
    e.crosswalk_source
FROM fw_to_scf_edges e
JOIN framework_requirements fr ON fr.id = e.framework_requirement_id
JOIN scf_anchors a ON a.id = e.scf_anchor_id
WHERE fr.framework_version_id = $1
  AND e.retired_at IS NULL
ORDER BY fr.code, a.scf_id
FOR UPDATE OF e;

-- name: RetireFwToScfEdge :exec
-- Retire one catalog edge the crosswalk no longer lists (#1971). The row and
-- its append-only tier-transition history stay; effective_fw_to_scf_edges
-- and the other readers stop seeing it. The importer writes a transition row
-- recording the retirement in the same transaction.
UPDATE fw_to_scf_edges
SET retired_at = now(),
    updated_at = now()
WHERE id = $1 AND retired_at IS NULL;

-- name: RestoreFwToScfEdge :exec
-- Clear retired_at on an edge a crosswalk lists again (#1971). The importer
-- writes a transition row recording the restore in the same transaction.
UPDATE fw_to_scf_edges
SET retired_at = NULL,
    updated_at = now()
WHERE id = $1;

-- name: ListFwToScfEdgesForRequirement :many
-- Reverse traversal — given a requirement, return all SCF anchors it maps
-- to with relationship type and strength. Joins through scf_anchors so the
-- caller gets the scf_id + family + title in one round trip.
SELECT
    e.id,
    e.framework_requirement_id,
    e.scf_anchor_id,
    e.relationship_type,
    e.strength,
    e.source_attribution,
    e.mapping_tier,
    e.rationale,
    a.scf_id,
    a.family,
    a.title AS anchor_title
FROM effective_fw_to_scf_edges e
JOIN scf_anchors a ON a.id = e.scf_anchor_id
WHERE e.framework_requirement_id = $1
ORDER BY e.strength DESC, a.scf_id;

-- name: CountFwToScfEdgesBySourceAttribution :one
-- Audit query — exposed for integration tests + the audit log.
SELECT count(*) FROM fw_to_scf_edges
WHERE source_attribution = $1 AND retired_at IS NULL;

-- ===== slice 483: crosswalk mapping-tier governance =====

-- name: GetFwToScfEdgeTier :one
-- Read the current trust tier of one edge by id. The transition store calls
-- this FOR UPDATE (see GetFwToScfEdgeTierForUpdate) inside the tx; this plain
-- variant is for read-only callers. Returns ErrNoRows for an unknown edge.
SELECT id, mapping_tier, source_attribution
FROM fw_to_scf_edges
WHERE id = $1 AND retired_at IS NULL;

-- name: GetFwToScfEdgeTierForUpdate :one
-- Row-lock the edge's tier inside the transition transaction so a concurrent
-- transition cannot race the read-validate-write window. Returns ErrNoRows for
-- an unknown edge (the handler maps that to 404).
SELECT id, mapping_tier, source_attribution
FROM fw_to_scf_edges
WHERE id = $1 AND retired_at IS NULL
FOR UPDATE;

-- name: SetFwToScfEdgeTier :exec
-- Flip ONLY the trust tier (the narrow column-level UPDATE grant — slice 483
-- D1). Legality of the move is enforced in Go (internal/crosswalktier state
-- machine) BEFORE this runs; this query is the unconditional write inside the
-- same tx that also inserts the audit row.
UPDATE fw_to_scf_edges
SET mapping_tier = $2,
    updated_at   = now()
WHERE id = $1;

-- name: InsertFwToScfEdgeTierTransition :one
-- Append the immutable audit row for a tier transition (threat-model R /
-- P0-483-4). Written in the SAME transaction as SetFwToScfEdgeTier.
INSERT INTO fw_to_scf_edge_tier_transitions (
    edge_id, reviewer_id, from_tier, to_tier, note
)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: ListFwToScfEdgeTierTransitions :many
-- Admin/maintainer-scoped read of an edge's transition history (newest first).
-- NOT on the public /anchors payload — reviewer identity stays behind the admin
-- boundary (threat-model I / P0-483-6).
SELECT *
FROM fw_to_scf_edge_tier_transitions
WHERE edge_id = $1
ORDER BY created_at DESC;

-- name: GetFrameworkVersionWithFramework :one
-- #3219: one version the caller may see, with its framework. RLS hides other
-- tenants' rows; the tenant predicate is the ADR 0026 second leg.
SELECT fv.id, fv.version, fv.status, fv.tenant_id,
       f.id AS framework_id, f.name AS framework_name, f.slug AS framework_slug, f.issuer
FROM framework_versions fv
JOIN frameworks f ON f.id = fv.framework_id
WHERE fv.id = sqlc.arg('version_id')
  AND (fv.tenant_id IS NULL OR fv.tenant_id = sqlc.arg('tenant_id'));

-- name: ListVersionRequirements :many
-- #3219: a version's requirements. #3220: mapped counts edges on the current
-- SCF release only, as default coverage does (any release when none is
-- current). needs_remap marks an active org mapping left on an older release
-- with no live edge on the current anchor of the same code: it was not carried
-- over, and coverage no longer counts it.
WITH current_scf AS (
    SELECT cfv.id
    FROM framework_versions cfv
    JOIN frameworks cf ON cf.id = cfv.framework_id
    WHERE cf.slug = 'scf' AND cf.tenant_id IS NULL AND cfv.status = 'current'
)
SELECT r.id, r.code, r.title, r.body,
       EXISTS (
           SELECT 1 FROM effective_fw_to_scf_edges e
           JOIN scf_anchors a ON a.id = e.scf_anchor_id
           WHERE e.framework_requirement_id = r.id
             AND e.relationship_type <> 'no_relationship'
             AND e.mapping_tier <> 'rejected'
             AND (a.framework_version_id IN (SELECT id FROM current_scf)
                  OR NOT EXISTS (SELECT 1 FROM current_scf))
       ) AS mapped,
       EXISTS (
           SELECT 1 FROM fw_to_scf_overlay_edges o
           JOIN scf_anchors la ON la.id = o.scf_anchor_id
           WHERE o.tenant_id = sqlc.arg('tenant_id')
             AND o.framework_requirement_id = r.id
             AND o.status = 'active'
             AND EXISTS (SELECT 1 FROM current_scf)
             AND la.framework_version_id NOT IN (SELECT id FROM current_scf)
             AND NOT EXISTS (
                 SELECT 1 FROM effective_fw_to_scf_edges e
                 JOIN scf_anchors a ON a.id = e.scf_anchor_id
                 WHERE e.framework_requirement_id = r.id
                   AND e.relationship_type <> 'no_relationship'
                   AND e.mapping_tier <> 'rejected'
                   AND a.framework_version_id IN (SELECT id FROM current_scf)
                   AND a.scf_id = la.scf_id
             )
       ) AS needs_remap
FROM framework_requirements r
WHERE r.framework_version_id = sqlc.arg('version_id')
  AND (r.tenant_id IS NULL OR r.tenant_id = sqlc.arg('tenant_id'))
ORDER BY r.code;
