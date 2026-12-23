-- Slice 029 -- notifications spine.
--
-- In-app notifications. Slice 029 dispatches a row per distinct prior
-- thread author when a new audit_note lands; the recipient sees it on
-- /v1/me/notifications. Future slices may reuse this spine for other
-- notification types (evidence freshness, policy acknowledgment, etc.).
--
-- All queries are tenant-scoped via the leading (tenant_id, ...); RLS
-- under FORCE keeps the cross-tenant boundary safe even on a
-- misconfigured query. The recipient_user_id filter is the second-line
-- protection -- a caller cannot list another user's notifications.

-- name: CreateNotification :one
-- Insert a single notification row. The payload is opaque JSONB; the
-- handler/dispatch layer is responsible for the shape consistency per
-- notification type.
INSERT INTO notifications (
    id, tenant_id, recipient_user_id, type, payload, created_at
)
VALUES ($1, $2, $3, $4, $5, now())
RETURNING *;

-- name: ListNotificationsForUser :many
-- Recipient-scoped list: unread first, then newest first within each
-- read-status bucket, id as the tie-break. The (tenant_id,
-- recipient_user_id) prefix of idx_notifications_recipient_unread_first
-- narrows the rows; the order is sorted per recipient.
--
-- hidden_types leaves out the kinds the recipient turned off in the app
-- (#3284). A nil slice arrives as NULL, hence the COALESCE: `<> ALL(NULL)`
-- would return nothing.
--
-- Paging is by row_limit with row_offset, or with the after_* cursor: the
-- read flag, created_at and id of the last row already returned (all three
-- together). A cursor does not shift when rows are marked read.
SELECT * FROM notifications
WHERE tenant_id         = sqlc.arg(tenant_id)
  AND recipient_user_id = sqlc.arg(recipient_user_id)
  AND type <> ALL(COALESCE(sqlc.narg(hidden_types)::text[], '{}'))
  AND (
    sqlc.narg(after_id)::uuid IS NULL
    OR (read_at IS NOT NULL) > sqlc.narg(after_read)::boolean
    OR ((read_at IS NOT NULL) = sqlc.narg(after_read)::boolean
        AND (created_at < sqlc.narg(after_created_at)::timestamptz
             OR (created_at = sqlc.narg(after_created_at)::timestamptz
                 AND id > sqlc.narg(after_id)::uuid)))
  )
ORDER BY (read_at IS NOT NULL), created_at DESC, id ASC
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountDigestNotificationsForUser :many
-- What an email, Slack or webhook digest counts (#3315): the recipient's
-- unread rows per type. It has no row limit, so no set of rows can crowd
-- out another.
--
-- sent_types are the kinds hidden in the app whose rows up to sent_before
-- the channel has already sent (notify.SentHidden). With no sent_types,
-- every unread row counts.
SELECT type, COUNT(*) AS unread_count
FROM notifications
WHERE tenant_id         = sqlc.arg(tenant_id)
  AND recipient_user_id = sqlc.arg(recipient_user_id)
  AND read_at IS NULL
  AND (
    type <> ALL(COALESCE(sqlc.narg(sent_types)::text[], '{}'))
    OR created_at > sqlc.narg(sent_before)::timestamptz
  )
GROUP BY type;

-- name: CountUnreadNotificationsForUser :one
-- Used by the /v1/me/notifications response to surface the unread count
-- in the page header. hidden_types: as ListNotificationsForUser.
SELECT COUNT(*) AS unread_count
FROM notifications
WHERE tenant_id         = sqlc.arg(tenant_id)
  AND recipient_user_id = sqlc.arg(recipient_user_id)
  AND type <> ALL(COALESCE(sqlc.narg(hidden_types)::text[], '{}'))
  AND read_at IS NULL;

-- name: MarkNotificationRead :one
-- Recipient-scoped mark-read. Idempotent: re-marking an already-read
-- notification preserves the original read_at (COALESCE keeps the
-- earliest timestamp).
UPDATE notifications
SET read_at = COALESCE(read_at, now())
WHERE tenant_id         = $1
  AND recipient_user_id = $2
  AND id                = $3
RETURNING *;
