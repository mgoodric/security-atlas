package staleness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/audit/notifications"
	"github.com/mgoodric/security-atlas/internal/db/advisorylock"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
	"github.com/mgoodric/security-atlas/internal/eval"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Store is the slice-439 rollup producer's data-access + write layer. It runs
// ONE tenant's rollup per call, under the tenant GUC the caller (the
// scheduler) has already established. Its only writes are slice-029
// notification rows + slice-439 idempotency-ledger rows — never the evidence
// ledger.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time

	// approachingWindow is the early-warning band width. Overridable for tests.
	approachingWindow time.Duration
}

// NewStore wires a Store over the application pool, which must be the
// atlas_app role (NOBYPASSRLS) so RLS is enforced.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:              pool,
		now:               func() time.Time { return time.Now().UTC() },
		approachingWindow: DefaultApproachingWindow,
	}
}

// TenantReport tallies one tenant's rollup pass.
type TenantReport struct {
	Recipients     int
	AlertsWritten  int
	AlertsDeduped  int
	DigestsWritten int
	DigestsDeduped int
	StaleControls  int
	ApprControls   int
}

// classified is one control's freshness projected to a band + the digest item.
type classified struct {
	band Band
	item DigestItem
	// bundleID identifies the control across its versions.
	bundleID string
	// hadEvidence is false when no version of the control ever had evidence. It
	// is stale but never "went" stale, so it counts in the digest and does not
	// alert.
	hadEvidence bool
	// hasRow is false until a refresh has seen this version.
	hasRow bool
}

// RollupTenant runs the staleness rollup for the tenant currently in ctx. The
// caller MUST have set the tenant GUC (the scheduler does this via
// tenancy.WithTenant before calling). In one transaction, under a per-tenant
// advisory lock, the pass:
//
//  1. reads the freshness read model and classifies each control into a band,
//  2. releases the alert claims of every control that is fresh again,
//  3. for each active user, writes one alert per control that newly went
//     stale and, once per digest week, one digest.
//
// Claims are per bundle, so uploading a new version of a stale control does not
// start a new episode.
//
// A user's first pass writes no alerts: it claims the current stale controls
// and leaves the digest as the one summary. A user who opted out of in_app is
// claimed the same way and written nothing, so opting back in does not release
// a backlog.
//
// Everything that decides "already sent" is in staleness_rollup_log, so it
// holds across restarts and replicas. Every write happens under THIS tenant's
// GUC; a recipient is always one of THIS tenant's users (threat-model I).
func (s *Store) RollupTenant(ctx context.Context) (TenantReport, error) {
	now := s.now()
	rep := TenantReport{}

	tenantID, err := tenantIDFromCtx(ctx)
	if err != nil {
		return rep, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return rep, fmt.Errorf("staleness: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenancy.ApplyTenant(ctx, tx); err != nil {
		return rep, err
	}
	if err := advisorylock.LockText(ctx, tx, advisorylock.StalenessRollup, tenantID.String()); err != nil {
		return rep, fmt.Errorf("staleness: lock: %w", err)
	}
	q := dbx.New(tx)

	// Read AFTER the lock, or an older read could re-claim a control another
	// replica just saw go fresh. Read THROUGH the tx: a second pool connection
	// would wait on this one when the pool holds only one.
	rows, err := q.ListStalenessControls(ctx, pgUUID(tenantID))
	if err != nil {
		return rep, fmt.Errorf("staleness: list freshness: %w", err)
	}
	if len(rows) == 0 {
		// The read model is not populated yet. This is not a run: claiming the
		// first pass or the week now would swallow both.
		return rep, tx.Commit(ctx)
	}
	classifiedRows := make([]classified, 0, len(rows))
	var notStale []string
	for _, r := range rows {
		controlID := uuid.UUID(r.ControlID.Bytes).String()
		var validUntil *time.Time
		if r.ValidUntil.Valid {
			validUntil = &r.ValidUntil.Time
		}
		band := Classify(Cell{ValidUntil: validUntil, IsStale: r.IsStale}, now, s.approachingWindow)
		if band != BandStale {
			notStale = append(notStale, alertKey(r.BundleID))
		}
		if band == BandFresh {
			continue
		}
		if band == BandStale {
			rep.StaleControls++
		} else {
			rep.ApprControls++
		}
		classifiedRows = append(classifiedRows, classified{
			band:        band,
			bundleID:    r.BundleID,
			hasRow:      r.HasRow,
			hadEvidence: validUntil != nil || r.EarlierHadEvidence,
			item: DigestItem{
				ControlID:      controlID,
				FreshnessClass: r.FreshnessClass,
				Band:           band.String(),
			},
		})
	}
	if len(notStale) > 0 {
		if err := q.ReleaseStalenessAlertClaims(ctx, dbx.ReleaseStalenessAlertClaimsParams{
			TenantID:  pgUUID(tenantID),
			DedupKeys: notStale,
		}); err != nil {
			return rep, fmt.Errorf("staleness: release claims: %w", err)
		}
	}

	users, err := q.ListActiveUsersForTenant(ctx, pgUUID(tenantID))
	if err != nil {
		return rep, fmt.Errorf("staleness: list users: %w", err)
	}
	rep.Recipients = len(users)

	week, periodStart, periodEnd := digestPeriod(now)

	for _, u := range users {
		recipient := uuid.UUID(u.ID.Bytes).String()
		optedIn, err := s.inAppEnabled(ctx, q, tenantID, u.ID)
		if err != nil {
			return rep, err
		}
		firstRun, err := s.claim(ctx, q, tenantID, recipient, kindAlert, baselineKey)
		if err != nil {
			return rep, err
		}

		// Per-control alerts: only the stale band fires (approaching is
		// digest-only, to keep alert volume honest).
		for _, c := range classifiedRows {
			if c.band != BandStale || !c.hadEvidence {
				continue
			}
			// No row: nobody has looked for this version's evidence, so the
			// next sweep decides. A first run claims it all the same: its
			// digest lists it, unless this week's digest went out before the
			// upgrade, and then nothing does.
			if !c.hasRow && !firstRun {
				continue
			}
			claimed, err := s.claim(ctx, q, tenantID, recipient, kindAlert, alertKey(c.bundleID))
			if err != nil {
				return rep, err
			}
			switch {
			case !claimed:
				rep.AlertsDeduped++
			case optedIn && !firstRun:
				if err := s.notify(ctx, q, tenantID, recipient, s.alertPayload(c.item)); err != nil {
					return rep, err
				}
				rep.AlertsWritten++
			}
		}

		// Weekly digest: one per recipient per digest week. The week is
		// claimed even with nothing to report, so a control going stale on
		// Wednesday does not produce a Wednesday digest.
		claimed, err := s.claim(ctx, q, tenantID, recipient, kindDigest, week)
		if err != nil {
			return rep, err
		}
		switch {
		case !claimed:
			rep.DigestsDeduped++
		case optedIn && len(classifiedRows) > 0:
			items := make([]DigestItem, 0, len(classifiedRows))
			for _, c := range classifiedRows {
				items = append(items, c.item)
			}
			payload := BuildDigestPayload(items, rep.StaleControls, rep.ApprControls, periodStart, periodEnd, FreshnessViewPath)
			if err := s.notify(ctx, q, tenantID, recipient, payload); err != nil {
				return rep, err
			}
			rep.DigestsWritten++
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return rep, fmt.Errorf("staleness: commit: %w", err)
	}
	return rep, nil
}

// inAppEnabled reads the user's in_app preference for the evidence_staleness
// event. Default-on-missing-row (slice-108 D3): no row means enabled. An
// explicit enabled=false row is the AC-7 opt-out.
func (s *Store) inAppEnabled(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, userID pgtype.UUID) (bool, error) {
	rows, err := q.ListUserNotificationPreferences(ctx, dbx.ListUserNotificationPreferencesParams{
		TenantID: pgUUID(tenantID),
		UserID:   userID,
	})
	if err != nil {
		return false, fmt.Errorf("staleness: read prefs: %w", err)
	}
	for _, r := range rows {
		if r.Event == "evidence_staleness" && r.Channel == "in_app" {
			return r.Enabled, nil
		}
	}
	return true, nil // default-on
}

// claim records dedup as delivered to recipient. It returns false when it
// already was: the insert's ON CONFLICT DO NOTHING is the idempotency guard.
func (s *Store) claim(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, recipient, kind, dedup string) (bool, error) {
	_, err := q.ClaimStalenessRollup(ctx, dbx.ClaimStalenessRollupParams{
		ID:              pgUUID(uuid.New()),
		TenantID:        pgUUID(tenantID),
		RecipientUserID: recipient,
		Kind:            kind,
		DedupKey:        dedup,
		NotificationID:  pgtype.UUID{},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("staleness: claim %s: %w", kind, err)
	}
	return true, nil
}

// notify writes one evidence.staleness notification, the type string the
// delivery channels consume.
func (s *Store) notify(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, recipient string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("staleness: marshal payload: %w", err)
	}
	if _, err := q.CreateNotification(ctx, dbx.CreateNotificationParams{
		ID:              pgUUID(uuid.New()),
		TenantID:        pgUUID(tenantID),
		RecipientUserID: recipient,
		Type:            notifications.TypeEvidenceStaleness,
		Payload:         raw,
	}); err != nil {
		return fmt.Errorf("staleness: write notification: %w", err)
	}
	return nil
}

func (s *Store) alertPayload(item DigestItem) AlertPayload {
	return AlertPayload{
		Subtype:          "alert",
		ControlID:        item.ControlID,
		FreshnessClass:   item.FreshnessClass,
		Band:             BandStale.String(),
		RecomputeMessage: fmt.Sprintf("Recomputed %s.", RecomputeIntervalText),
		Message:          alertMessage(item.FreshnessClass),
		FreshnessViewURL: FreshnessViewPath,
	}
}

// Ledger kinds (the table's CHECK) and alert dedup keys.
const (
	kindAlert   = "staleness_alert"
	kindDigest  = "staleness_digest"
	baselineKey = "alert:baseline"
)

// digestHour is how far into Monday (UTC) the digest week starts.
const digestHour = 9 * time.Hour

// alertKey is the claim on one control, whichever version is active. The
// "bundle:" segment keeps a bundle id from colliding with baselineKey.
func alertKey(bundleID string) string { return "alert:bundle:" + bundleID }

// digestPeriod names the digest owed at `now`: its ledger key and the ISO week
// it covers. Shifting by digestHour makes the week roll over at Monday 09:00
// UTC, so any pass in the following seven days can still send it.
func digestPeriod(now time.Time) (string, time.Time, time.Time) {
	at := now.UTC().Add(-digestHour)
	start, end := isoWeekBounds(at)
	return "digest:" + isoWeekKey(at), start, end
}

// isoWeekKey is the digest idempotency bucket: one digest per ISO-week.
func isoWeekKey(now time.Time) string {
	y, w := now.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// isoWeekBounds returns the [Monday 00:00, next-Monday 00:00) UTC bounds of
// the ISO week containing `now` — the period the digest states it covers.
func isoWeekBounds(now time.Time) (time.Time, time.Time) {
	u := now.UTC()
	// Go's Weekday: Sunday=0..Saturday=6. ISO weeks start Monday.
	offset := (int(u.Weekday()) + 6) % 7 // days since Monday
	monday := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -offset)
	return monday, monday.AddDate(0, 0, 7)
}

func tenantIDFromCtx(ctx context.Context) (uuid.UUID, error) {
	tenantStr, err := tenancy.TenantFromContext(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(tenantStr)
	if err != nil {
		return uuid.Nil, fmt.Errorf("staleness: parse tenant id: %w", err)
	}
	return id, nil
}

func pgUUID(u uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: u, Valid: true}
}

// freshnessMaxAgeProbe keeps the eval dependency referenced for the package
// doc's invariant note (the threshold is owned by eval.FreshnessMaxAge, used
// transitively via the freshness read model's valid_until). Compile-time only.
var _ = eval.FreshnessMaxAge
