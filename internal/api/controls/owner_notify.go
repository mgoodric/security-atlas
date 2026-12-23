// #3231: telling a user they were made a control's owner.

package controls

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/audit/notifications"
	"github.com/mgoodric/security-atlas/internal/control/attestation"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// notifyNewOwner writes ONE in-app notification to ownerID covering
// controlIDs, the controls whose owner this request changed to them. It runs
// in the assignment's transaction, so an assignment and its notification
// commit together. Nothing is written when no owner changed, when the actor
// assigned themselves, or when the owner turned the in-app channel off for
// this kind.
func notifyNewOwner(
	ctx context.Context,
	tx pgx.Tx,
	q *dbx.Queries,
	tenantID, actorID, ownerID uuid.UUID,
	controlIDs []uuid.UUID,
) error {
	if len(controlIDs) == 0 || actorID == ownerID {
		return nil
	}
	prefs, err := q.ListUserNotificationPreferences(ctx, dbx.ListUserNotificationPreferencesParams{
		TenantID: pgUUID(tenantID),
		UserID:   pgUUID(ownerID),
	})
	if err != nil {
		return fmt.Errorf("owner notification preferences: %w", err)
	}
	for _, p := range prefs {
		if p.Event == notifications.EventControlOwnerAssigned && p.Channel == "in_app" && !p.Enabled {
			return nil
		}
	}

	rows, err := tx.Query(ctx,
		`SELECT id, COALESCE(NULLIF(control_own_id(external_refs), ''), scf_id, ''),
		        title, implementation_type::text
		   FROM controls WHERE tenant_id = $1 AND id = ANY($2::uuid[])
		  ORDER BY scf_id NULLS LAST, title, id`, tenantID, controlIDs)
	if err != nil {
		return fmt.Errorf("owner notification controls: %w", err)
	}
	defer rows.Close()
	payload := notifications.ControlOwnerPayload{AssignedBy: actorID.String()}
	for rows.Next() {
		var (
			id                   uuid.UUID
			shownID, title, impl string
		)
		if err := rows.Scan(&id, &shownID, &title, &impl); err != nil {
			return fmt.Errorf("scan owner notification control: %w", err)
		}
		// #3344: the control's own ID leads, else its SCF code.
		if shownID != "" {
			title = shownID + " — " + title
		}
		action, link := attestation.Need(id.String(), impl)
		payload.Controls = append(payload.Controls, notifications.OwnedControl{
			ControlID: id.String(), Title: title, Action: action, Link: link,
		})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("owner notification controls: %w", err)
	}
	if len(payload.Controls) == 0 {
		return nil
	}
	// The controls list shows every control they own, whatever its
	// lifecycle. Needs attention lists active controls with work only, so
	// for imported (draft) controls it could be empty (#3256).
	payload.Link = "/controls?owner=" + ownerID.String()
	if len(payload.Controls) == 1 {
		payload.Link = payload.Controls[0].Link
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal owner notification: %w", err)
	}
	if _, err := q.CreateNotification(ctx, dbx.CreateNotificationParams{
		ID:              pgUUID(uuid.New()),
		TenantID:        pgUUID(tenantID),
		RecipientUserID: ownerID.String(),
		Type:            notifications.TypeControlOwnerAssigned,
		Payload:         raw,
	}); err != nil {
		return fmt.Errorf("insert owner notification: %w", err)
	}
	return nil
}
