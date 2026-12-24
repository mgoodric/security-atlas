package boardnarrative

import (
	"github.com/mgoodric/security-atlas/internal/approvalreset"
	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ContentHash covers what an approver of a section sees: its section, period,
// texts, citations and model provenance. The read returns it; approve and
// reject take it back.
func ContentHash(r dbx.BoardNarrativeSection) string {
	return approvalreset.Hash("board_narrative_section", r.ID.Bytes, r.SectionKey, r.PeriodEnd, r.RawDraft,
		r.OperatorEdit, r.FinalText, approvalreset.JSONValue(r.Citations),
		r.PromptVersion, r.ModelName, r.ModelVersion, r.ModelProvider)
}
