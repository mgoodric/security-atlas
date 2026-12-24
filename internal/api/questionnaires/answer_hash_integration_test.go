//go:build integration

package questionnaires

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// shownHash is the content hash a page loading the answer now would hold.
func shownHash(t *testing.T, admin *pgxpool.Pool, answerID string) string {
	t.Helper()
	var tenant string
	if err := admin.QueryRow(context.Background(),
		`SELECT tenant_id::text FROM questionnaire_answers WHERE id = $1`, answerID).Scan(&tenant); err != nil {
		t.Fatalf("read answer tenant: %v", err)
	}
	tid, aid := pgUUIDOf(t, tenant), pgUUIDOf(t, answerID)
	row, err := dbx.New(admin).GetQuestionnaireAnswerByID(context.Background(),
		dbx.GetQuestionnaireAnswerByIDParams{TenantID: tid, ID: aid})
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}
	return approvalreset.AnswerHash(row)
}

func pgUUIDOf(t *testing.T, s string) (u pgtype.UUID) {
	t.Helper()
	if err := u.Scan(s); err != nil {
		t.Fatalf("uuid %q: %v", s, err)
	}
	return u
}
