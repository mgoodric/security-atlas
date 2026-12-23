//go:build integration

package dbtest

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SCFFrameworkID returns the global SCF framework, creating it when the
// database has none. Fixtures use it instead of inserting their own row:
// UNIQUE (tenant_id, slug) treats NULL tenants as distinct, so
// ON CONFLICT DO NOTHING adds another 'scf' row on every call (#3333).
//
// A database that already holds several such rows gets the one with the
// newest current release, so a release is found across all of them before
// a fixture creates one. A new row takes the SCF importer's id, so a later
// real import updates it rather than adding a second.
//
// admin must be the migrate (BYPASSRLS) pool.
func SCFFrameworkID(t testing.TB, admin *pgxpool.Pool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	const find = `
		SELECT f.id FROM frameworks f
		LEFT JOIN framework_versions v ON v.framework_id = f.id AND v.status = 'current'
		WHERE f.slug = 'scf' AND f.tenant_id IS NULL
		ORDER BY v.created_at DESC NULLS LAST, f.created_at
		LIMIT 1`
	var id uuid.UUID
	if err := admin.QueryRow(ctx, find).Scan(&id); err == nil {
		return id
	}
	if _, err := admin.Exec(ctx, `
		INSERT INTO frameworks (id, tenant_id, slug, name, issuer)
		VALUES ($1, NULL, 'scf', 'Secure Controls Framework', 'Secure Controls Framework Council')
		ON CONFLICT (id) DO NOTHING`, SCFImporterFrameworkID()); err != nil {
		t.Fatalf("insert SCF framework: %v", err)
	}
	if err := admin.QueryRow(ctx, find).Scan(&id); err != nil {
		t.Fatalf("read SCF framework: %v", err)
	}
	return id
}

// SCFImporterFrameworkID mirrors the deterministic id in
// internal/api/scfimport, which this leaf package does not import. A test
// there holds the two equal.
func SCFImporterFrameworkID() uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceDNS, []byte("security-atlas/scfimport/scf"))
}
