package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type roleAnswer struct {
	role          string
	super, bypass bool
	err           error
}

func (a roleAnswer) Scan(dest ...any) error {
	if a.err != nil {
		return a.err
	}
	*dest[0].(*string), *dest[1].(*bool), *dest[2].(*bool) = a.role, a.super, a.bypass
	return nil
}

// roleDB answers one query per entry and repeats the last.
type roleDB struct {
	answers []roleAnswer
	calls   int
}

func (d *roleDB) QueryRow(context.Context, string, ...any) pgx.Row {
	a := d.answers[min(d.calls, len(d.answers)-1)]
	d.calls++
	return a
}

func TestCheckAppRole(t *testing.T) {
	t.Parallel()
	down := errors.New("connection refused")
	for name, tc := range map[string]struct {
		answer  roleAnswer
		wantErr error
	}{
		"atlas_app":           {answer: roleAnswer{role: "atlas_app"}},
		"superuser":           {answer: roleAnswer{role: "postgres", super: true, bypass: true}, wantErr: errWrongAppRole},
		"migrate role":        {answer: roleAnswer{role: "atlas_migrate", bypass: true}, wantErr: errWrongAppRole},
		"other plain role":    {answer: roleAnswer{role: "someone"}, wantErr: errWrongAppRole},
		"atlas_app bypassrls": {answer: roleAnswer{role: "atlas_app", bypass: true}, wantErr: errWrongAppRole},
		"atlas_app superuser": {answer: roleAnswer{role: "atlas_app", super: true}, wantErr: errWrongAppRole},
		"unreachable":         {answer: roleAnswer{err: down}, wantErr: down},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkAppRole(context.Background(), &roleDB{answers: []roleAnswer{tc.answer}})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if errors.Is(err, errWrongAppRole) && !strings.Contains(err.Error(), "Set DATABASE_URL_APP") {
				t.Fatalf("message names no fix: %v", err)
			}
		})
	}
}

func TestAwaitAppRole(t *testing.T) {
	t.Parallel()
	refused := roleAnswer{err: errors.New("password authentication failed (SQLSTATE 28P01)")}
	for name, tc := range map[string]struct {
		last    roleAnswer
		wantErr error
	}{
		"then right": {last: roleAnswer{role: "atlas_app"}},
		"then wrong": {last: roleAnswer{role: "postgres", super: true}, wantErr: errWrongAppRole},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := &roleDB{answers: []roleAnswer{refused, refused, tc.last}}
			err := awaitAppRole(context.Background(), db, time.Millisecond, io.Discard)
			if !errors.Is(err, tc.wantErr) || db.calls != 3 {
				t.Fatalf("err = %v after %d calls, want %v after 3", err, db.calls, tc.wantErr)
			}
		})
	}
	t.Run("shutdown while unreachable", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := awaitAppRole(ctx, &roleDB{answers: []roleAnswer{refused}}, time.Millisecond, io.Discard); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	})
}
