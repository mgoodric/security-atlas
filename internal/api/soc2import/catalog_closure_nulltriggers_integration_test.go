//go:build integration

package soc2import_test

// #3189: a SET NULL child's UPDATE triggers are listed only when the delete
// would actually null a row of it. The child is a throwaway table made in the
// planning transaction, which is rolled back.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgoodric/security-atlas/internal/tenantpurge"
)

func TestClosure_SetNullChildTriggersListedOnlyWhenRowsAreNulled(t *testing.T) {
	pool := safetySetup(t)
	ctx := context.Background()
	ids := seedStray(t, pool)

	plan := func(pointInto string) []tenantpurge.UserTrigger {
		t.Helper()
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, ddl := range []string{
			`CREATE TABLE public.t3189_child (id uuid PRIMARY KEY, version_id uuid REFERENCES framework_versions (id) ON DELETE SET NULL)`,
			`CREATE FUNCTION public.t3189_child_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$`,
			`CREATE TRIGGER t3189_child_probe BEFORE UPDATE ON public.t3189_child FOR EACH ROW EXECUTE FUNCTION public.t3189_child_fn()`,
		} {
			if _, err := tx.Exec(ctx, ddl); err != nil {
				t.Fatalf("%s: %v", ddl, err)
			}
		}
		if pointInto != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO public.t3189_child (id, version_id) VALUES ($1, $2)`, uuid.New(), pointInto); err != nil {
				t.Fatal(err)
			}
		}
		closure, err := tenantpurge.PlanClosure(ctx, tx, tenantpurge.Root{
			Table: tenantpurge.TableRef{Schema: "public", Name: "frameworks"},
			Where: "slug = $1 AND tenant_id IS NULL",
			Args:  []any{safetySlug},
		})
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		return closure.Plan().Triggers
	}
	has := func(ts []tenantpurge.UserTrigger) bool {
		for _, tg := range ts {
			if tg.Trigger == "t3189_child_probe" {
				return true
			}
		}
		return false
	}

	if got := plan(""); has(got) {
		t.Errorf("no row of t3189_child is nulled, yet its trigger is listed: %+v", got)
	}
	if got := plan(ids.versionID); !has(got) {
		t.Errorf("a row of t3189_child is nulled, yet its trigger is not listed: %+v", got)
	}
}
