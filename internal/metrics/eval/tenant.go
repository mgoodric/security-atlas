package eval

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// tenantDB is how an evaluator reads the database. The tenant GUC is set per
// transaction, so a query on the bare pool sees no rows on the app role and
// the metric records "no data" (#3369). Evaluators hold a tenantDB, never the
// pool; tenant_guard_test.go enforces it.
type tenantDB struct{ pool *pgxpool.Pool }

// scanRow runs a one-row query in a transaction scoped to ctx's tenant and
// scans it into dest. It errors when ctx carries no tenant.
func (d tenantDB) scanRow(ctx context.Context, dest []any, query string, args ...any) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := tenancy.ApplyTenant(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, query, args...).Scan(dest...)
	})
}
