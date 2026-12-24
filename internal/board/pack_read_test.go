package board

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// A stored draft can lack a section the current release renders. It still
// reads, with the text that was stored for it.
func TestStoredPackFromRow_DraftMissingSectionsKeepsStoredNarrative(t *testing.T) {
	t.Parallel()
	got, err := storedPackFromRow(context.Background(), dbx.BoardPack{
		Status:      PackStatusDraft,
		Content:     []byte(`{"period_end":"2026-03-31","status":"draft","sections":{}}`),
		NarrativeMd: "Stored text.",
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.NarrativeMd != "Stored text." {
		t.Errorf("narrative = %q, want the stored text", got.NarrativeMd)
	}
}

// The fallback serves the stored text and nothing else: no section's current
// text, and no approval line that was not stored.
func TestStoredPackFromRow_FallbackServesOnlyTheStoredText(t *testing.T) {
	t.Parallel()
	got, err := storedPackFromRow(context.Background(), dbx.BoardPack{
		Status: PackStatusDraft,
		Content: []byte(`{"period_end":"2026-03-31","status":"draft","sections":{` +
			`"posture":{"templated_text":"Current posture text.","approved":true}}}`),
		NarrativeMd: "Stored text.",
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.NarrativeMd != "Stored text." {
		t.Errorf("narrative = %q, want only the stored text", got.NarrativeMd)
	}
}

// Only a missing section falls back to the stored text.
func TestDraftNarrative_OtherRenderErrorsAreReturned(t *testing.T) {
	t.Parallel()
	other := errors.New("invented render failure")
	_, err := draftNarrative(context.Background(), uuid.New(), Pack{}, "Stored text.",
		func(Pack) (string, error) { return "", other })
	if !errors.Is(err, other) {
		t.Errorf("err = %v, want the render error", err)
	}
}

// Not parallel: it swaps the default logger.
func TestStoredPackFromRow_FallbackIsLoggedOnceWithoutContent(t *testing.T) {
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	row := dbx.BoardPack{
		Status: PackStatusDraft,
		Content: []byte(`{"period_end":"2026-03-31","status":"draft","sections":{` +
			`"posture":{"templated_text":"Current posture text."}}}`),
		NarrativeMd: "Stored text.",
	}
	row.ID = pgUUID(uuid.MustParse("00000000-0000-4000-8000-000000000001"))
	if _, err := storedPackFromRow(context.Background(), row); err != nil {
		t.Fatalf("read: %v", err)
	}
	logged := out.String()
	if n := strings.Count(logged, "\n"); n != 1 {
		t.Fatalf("log lines = %d, want 1: %q", n, logged)
	}
	for _, want := range []string{"pack_id=00000000-0000-4000-8000-000000000001", "section_key=" + SectionKeys[1]} {
		if !strings.Contains(logged, want) {
			t.Errorf("log %q lacks %q", logged, want)
		}
	}
	for _, unwanted := range []string{"Stored text", "posture text"} {
		if strings.Contains(logged, unwanted) {
			t.Errorf("log carries content: %q", logged)
		}
	}
}
