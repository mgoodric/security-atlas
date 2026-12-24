// The text a person approves is not blank and its citations resolve,
// whatever the client did before sending it.
package qaisuggest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ApprovalResolver resolves citations inside the approving transaction.
type ApprovalResolver interface {
	CitationResolver
	ResolveEditor(ctx context.Context, typ string, id uuid.UUID) (bool, error)
}

// ApprovalCheck judges the locked row an approval would cover.
type ApprovalCheck func(ctx context.Context, row dbx.QuestionnaireAnswer, res ApprovalResolver) error

// UnapprovableError refuses an approval and names what does not resolve.
type UnapprovableError struct{ Problems []string }

func (e *UnapprovableError) Error() string {
	return "this answer cannot be approved: " + strings.Join(e.Problems, "; ")
}

// checkFinalText returns an *UnapprovableError when narrative may not be
// approved for the answer. Every id in the text and every citation on the
// stored row must resolve, and the answer must cite something. stored is the
// row's citations: AI-draft entries are {kind, id}, editor entries {type, id}.
func checkFinalText(ctx context.Context, res ApprovalResolver, stored []byte, narrative string) error {
	if strings.TrimSpace(narrative) == "" {
		return &UnapprovableError{Problems: []string{"the narrative is empty"}}
	}
	var cites []struct {
		Kind string `json:"kind"`
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &cites); err != nil {
			return fmt.Errorf("qaisuggest: read answer citations: %w", err)
		}
	}

	ids := parseCitedIDs(narrative)
	editorType := map[uuid.UUID]string{}
	var editorIDs []uuid.UUID
	for _, c := range cites {
		id, err := uuid.Parse(c.ID)
		switch {
		case err != nil:
		case c.Type != "":
			editorType[id] = c.Type
			editorIDs = append(editorIDs, id)
		default:
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 && len(editorIDs) == 0 {
		return &UnapprovableError{Problems: []string{"it has no citation"}}
	}

	var problems []string
	seen := map[uuid.UUID]bool{}
	for _, id := range append(editorIDs, ids...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		var (
			ok  bool
			err error
		)
		if typ := editorType[id]; typ != "" {
			ok, err = res.ResolveEditor(ctx, typ, id)
		} else {
			_, ok, err = res.Resolve(ctx, id)
		}
		if err != nil {
			return fmt.Errorf("qaisuggest: resolve citation: %w", err)
		}
		if !ok {
			problems = append(problems, "citation "+id.String()+" does not resolve")
		}
	}
	if len(problems) > 0 {
		return &UnapprovableError{Problems: problems}
	}
	return nil
}
