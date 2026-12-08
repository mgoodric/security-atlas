//go:build integration

package oauthclient_test

// #3189: the unbound-rows dry run names user triggers on the tables a purge
// would delete from, since its whole-table ledger counts do not see a trigger
// that updates a ledger row or balances a delete with an insert.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/auth/oauthclient"
)

func TestListUnboundWithTriggers_NamesAUserTriggerOnAPurgeableTable(t *testing.T) {
	tx := beginRolledBack(t)
	ctx := context.Background()
	// UPDATE only: a BEFORE DELETE trigger would make risks a delete-guarded,
	// retained table, and the purge would not delete from it.
	seedRisk(t, tx, uuid.Nil)
	for _, ddl := range []string{
		`CREATE FUNCTION public.t3189_unbound_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$`,
		`CREATE TRIGGER t3189_unbound_probe BEFORE UPDATE ON risks FOR EACH ROW EXECUTE FUNCTION public.t3189_unbound_fn()`,
	} {
		if _, err := tx.Exec(ctx, ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}
	_, got, err := oauthclient.ListUnboundWithTriggers(ctx, tx)
	if err != nil {
		t.Fatalf("ListUnboundWithTriggers: %v", err)
	}
	for _, tg := range got {
		if tg.Trigger == "t3189_unbound_probe" {
			if tg.Table != "risks" || tg.Events != "UPDATE" {
				t.Fatalf("trigger = %+v, want it on risks firing on UPDATE", tg)
			}
			return
		}
	}
	t.Fatalf("Triggers = %+v, want t3189_unbound_probe", got)
}
