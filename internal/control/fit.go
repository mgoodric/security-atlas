package control

// The fit a person states for a picked SCF anchor (#3215, #3319). Every path
// that asks a person uses it: mapping an unanchored control and approving a
// control import row.

import (
	"errors"
	"fmt"
	"strings"
)

// maxAnchorFitNote caps an anchor fit note, in characters.
const maxAnchorFitNote = 2000

var (
	// ErrFitRequired: a picked anchor came without saying how well it fits.
	ErrFitRequired = errors.New("control: anchor_fit is required: exact, or partial with a note saying what the anchor misses")
	// ErrPartialNoteRequired: a partial fit came without saying what the
	// anchor misses.
	ErrPartialNoteRequired = errors.New("control: anchor_fit_note is required when anchor_fit is partial: say what the anchor misses")
	// ErrFitNoteWithExact: an exact fit came with a note, which would be
	// dropped.
	ErrFitNoteWithExact = errors.New("control: anchor_fit_note is only for a partial fit: remove it, or set anchor_fit to partial")
	// ErrFitNoteTooLong: the note exceeds maxAnchorFitNote.
	ErrFitNoteTooLong = fmt.Errorf("control: the note exceeds %d characters", maxAnchorFitNote)
)

// StatedFit checks the fit a person stated: exact with no note, or partial
// with a note saying what the anchor misses. There is no default. It returns
// the note to record.
func StatedFit(fit, note string) (string, error) {
	note = strings.TrimSpace(note)
	switch {
	case fit != AnchorFitExact && fit != AnchorFitPartial:
		return "", ErrFitRequired
	case len([]rune(note)) > maxAnchorFitNote:
		return "", ErrFitNoteTooLong
	case fit == AnchorFitExact && note != "":
		return "", ErrFitNoteWithExact
	case fit == AnchorFitPartial && note == "":
		return "", ErrPartialNoteRequired
	}
	return note, nil
}
