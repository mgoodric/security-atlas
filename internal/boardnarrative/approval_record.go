package boardnarrative

// #3508: one decision_audit_log row per approval. It holds what was approved,
// by which model and prompt, and how the approved text differs from the model
// draft. The difference repeats draft text, so the unified log gives it to
// tenant admins only (internal/api/adminauditlog/payloadgate.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/db/dbx"
)

// ActionApprove is the audit-log action an approval is recorded under.
const ActionApprove = "board_narrative.approve"

const (
	// maxDifferenceBytes bounds the recorded difference. Past it the last
	// line is cut and difference_truncated is set.
	maxDifferenceBytes = 16 << 10
	// maxDiffCells bounds the line-matching table. Past it every line of the
	// changed stretch is listed as removed or added.
	maxDiffCells = 1 << 20
)

// approvalRecord is the JSON stored in the row's reason. The approver is the
// row's user_id and the time its occurred_at.
type approvalRecord struct {
	Section             string   `json:"section"`
	PeriodEnd           string   `json:"period_end"`
	ModelName           string   `json:"model_name"`
	ModelVersion        string   `json:"model_version"`
	PromptVersion       string   `json:"prompt_version"`
	TextChanged         bool     `json:"text_changed"`
	Difference          []string `json:"difference,omitempty"`
	DifferenceTruncated bool     `json:"difference_truncated,omitempty"`
}

// recordApproval writes the approval's audit row on the approval's own
// transaction. draft is the section as locked before the approval.
func recordApproval(ctx context.Context, q *dbx.Queries, tenantID uuid.UUID, p ApproveParams, draft dbx.BoardNarrativeSection) error {
	diff, truncated := boundLines(diffLines(draft.RawDraft, p.FinalText), maxDifferenceBytes)
	reason, err := json.Marshal(approvalRecord{
		Section:             draft.SectionKey,
		PeriodEnd:           draft.PeriodEnd,
		ModelName:           draft.ModelName,
		ModelVersion:        draft.ModelVersion,
		PromptVersion:       draft.PromptVersion,
		TextChanged:         draft.RawDraft != p.FinalText,
		Difference:          diff,
		DifferenceTruncated: truncated,
	})
	if err != nil {
		return fmt.Errorf("boardnarrative: encode approval record: %w", err)
	}
	if err := q.InsertBoardNarrativeAudit(ctx, dbx.InsertBoardNarrativeAuditParams{
		TenantID:   pgUUID(tenantID),
		UserID:     p.Approver,
		Action:     ActionApprove,
		ResourceID: p.RecordID.String(),
		Reason:     string(reason),
	}); err != nil {
		return fmt.Errorf("boardnarrative: audit approval: %w", err)
	}
	return nil
}

// diffLines returns the lines of draft missing from final, prefixed "- ", and
// the lines of final missing from draft, prefixed "+ ", in document order.
func diffLines(draft, final string) []string {
	if draft == final {
		return nil
	}
	a, b := strings.Split(draft, "\n"), strings.Split(final, "\n")
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}

	// common[i][j] is the longest common subsequence of a[i:] and b[j:].
	var common [][]int
	if len(a)*len(b) <= maxDiffCells {
		common = make([][]int, len(a)+1)
		for i := range common {
			common[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
	}

	var out []string
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case common != nil && i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || common == nil || common[i+1][j] >= common[i][j+1]):
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	return out
}

// boundLines keeps the leading lines that fit in limit bytes, cutting the
// last one at a character boundary, and reports whether anything was dropped.
func boundLines(lines []string, limit int) ([]string, bool) {
	used := 0
	for i, line := range lines {
		if used+len(line) > limit {
			cut := limit - used
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			out := lines[:i:i]
			if cut > 0 {
				out = append(out, line[:cut])
			}
			return out, true
		}
		used += len(line)
	}
	return lines, false
}
