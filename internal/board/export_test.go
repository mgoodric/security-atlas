package board

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// BuildPackHTML is the PDF source, for tests that read it without a browser.
func BuildPackHTML(sp StoredPack) string { return buildPackHTML(sp) }

// NameFindings runs the findings naming alone, as the tenant in ctx.
func NameFindings(ctx context.Context, s *PackStore, findings []Finding) error {
	return s.inPgxTx(ctx, func(ctx context.Context, tx pgx.Tx, _ *dbx.Queries, tenantID uuid.UUID) error {
		return nameFindings(ctx, tx, tenantID, findings)
	})
}
