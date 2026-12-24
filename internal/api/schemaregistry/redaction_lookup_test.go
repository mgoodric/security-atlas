package schemaregistry

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRedactionRulesForReturnsLookupError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const tenant = "11111111-1111-1111-1111-111111111111"

	// A closed pool fails every read without needing a server.
	pool, err := pgxpool.New(ctx, "postgres://nobody@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	rules, err := NewService(pool).RedactionRulesFor(ctx, tenant, "example.kind.v1", "1.0.0")
	if err == nil || errors.Is(err, ErrUnknownKind) {
		t.Fatalf("failed read: rules=%v err=%v, want the read error", rules, err)
	}

	for _, id := range []string{tenant, ""} {
		rules, err = NewService(nil).RedactionRulesFor(ctx, id, "example.kind.v1", "1.0.0")
		if !errors.Is(err, ErrUnknownKind) {
			t.Fatalf("unknown kind, tenant %q: rules=%v err=%v, want ErrUnknownKind", id, rules, err)
		}
	}
}

func TestRedactionRulesForKindWithoutRules(t *testing.T) {
	t.Parallel()
	svc, err := NewEmbedded(PlatformSchemasFS())
	if err != nil {
		t.Fatal(err)
	}
	rules, err := svc.RedactionRulesFor(context.Background(), "", "manual.upload.v1", "1.0.0")
	if err != nil || len(rules) != 0 {
		t.Fatalf("rules=%v err=%v, want none", rules, err)
	}
}
