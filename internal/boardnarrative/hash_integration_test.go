//go:build integration

package boardnarrative_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/boardnarrative"
)

// shownHash is the content hash a page loading the section now would hold.
func shownHash(t *testing.T, store *boardnarrative.Store, ctx context.Context, id uuid.UUID) string {
	t.Helper()
	rec, err := store.GetSection(ctx, id)
	if err != nil {
		t.Fatalf("GetSection: %v", err)
	}
	return boardnarrative.ContentHash(rec)
}
