package superadmin_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgoodric/security-atlas/internal/auth/superadmin"
)

func TestConfirm(t *testing.T) {
	t.Parallel()
	admin := uuid.New()
	set := superadmin.CheckerFunc(func(_ context.Context, id uuid.UUID) (bool, error) {
		return id == admin, nil
	})
	failing := superadmin.CheckerFunc(func(context.Context, uuid.UUID) (bool, error) {
		return true, errors.New("db down")
	})

	cases := []struct {
		name    string
		checker superadmin.Checker
		subject string
		want    bool
	}{
		{"prefixed subject in table", set, "user:" + admin.String(), true},
		{"bare subject in table", set, admin.String(), true},
		{"subject not in table", set, "user:" + uuid.NewString(), false},
		{"non-UUID subject", set, "key_abc123", false},
		{"nil checker fails closed", nil, admin.String(), false},
		{"query error fails closed", failing, admin.String(), false},
		{"pool-less DB checker fails closed", superadmin.NewDBChecker(nil), admin.String(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := superadmin.Confirm(context.Background(), tc.checker, tc.subject); got != tc.want {
				t.Errorf("Confirm = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDBChecker_NoPool(t *testing.T) {
	t.Parallel()
	_, err := superadmin.NewDBChecker(nil).IsSuperAdmin(context.Background(), uuid.New())
	if !errors.Is(err, superadmin.ErrNoPool) {
		t.Errorf("err = %v, want ErrNoPool", err)
	}
}

// Both lookups answer with an error, never "no grant", when they cannot ask:
// the reset-link guard reads false as "safe to proceed".
func TestDBChecker_CannotAnswer(t *testing.T) {
	t.Parallel()
	unreachable, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(unreachable.Close)

	noPool, down := superadmin.NewDBChecker(nil), superadmin.NewDBChecker(unreachable)
	for name, lookup := range map[string]func(context.Context, uuid.UUID) (bool, error){
		"IsSuperAdmin, unreachable":      down.IsSuperAdmin,
		"HasGrantAnyStatus, no pool":     noPool.HasGrantAnyStatus,
		"HasGrantAnyStatus, unreachable": down.HasGrantAnyStatus,
	} {
		if _, err := lookup(context.Background(), uuid.New()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := noPool.HasGrantAnyStatus(context.Background(), uuid.New()); !errors.Is(err, superadmin.ErrNoPool) {
		t.Errorf("err = %v, want ErrNoPool", err)
	}
}

// The boot check warns when it cannot answer, and returns.
func TestWarnIfNoneUsable_CannotTell(t *testing.T) {
	t.Parallel()
	unreachable, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(unreachable.Close)
	var out bytes.Buffer
	superadmin.WarnIfNoneUsable(context.Background(), unreachable, slog.New(slog.NewTextHandler(&out, nil)))
	if !strings.Contains(out.String(), "could not check") {
		t.Errorf("log = %q", out.String())
	}
}

// Pin fails when it cannot take a connection, and hands back nothing a caller
// could ask.
func TestDBChecker_PinCannotConnect(t *testing.T) {
	t.Parallel()
	unreachable, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(unreachable.Close)

	for name, checker := range map[string]*superadmin.DBChecker{
		"no pool":     superadmin.NewDBChecker(nil),
		"unreachable": superadmin.NewDBChecker(unreachable),
	} {
		grants, release, err := checker.Pin(context.Background())
		if err == nil || grants != nil || release != nil {
			t.Errorf("%s: Pin = %v, release set %t, err %v; want only an error", name, grants, release != nil, err)
		}
	}
	if _, _, err := superadmin.NewDBChecker(nil).Pin(context.Background()); !errors.Is(err, superadmin.ErrNoPool) {
		t.Errorf("err = %v, want ErrNoPool", err)
	}
}
