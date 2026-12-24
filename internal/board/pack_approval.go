// A section's approval covers the content the approver saw. This file
// decides which approvals an edit leaves standing.
package board

import (
	"bytes"
	"encoding/json"

	"github.com/mgoodric/security-atlas/internal/approvalreset"
)

// editPack applies edit to p and reports the sections whose approval the
// edit withdrew. changed is false when there is nothing to write.
//
// An edit that changes content never approves it in the same call: the
// re-rendered text has not been shown to anyone yet. An approval-only edit
// does not re-render, so it covers exactly the stored text.
func editPack(p Pack, edit SectionEdit) (out Pack, reset []string, changed bool, err error) {
	target := p.Sections[edit.SectionKey]
	contentChange, err := changesContent(target, edit)
	if err != nil {
		return Pack{}, nil, false, err
	}
	if !contentChange {
		if edit.Approved == nil || *edit.Approved == target.Approved {
			return p, nil, false, nil
		}
		sections := make(map[string]Section, len(p.Sections))
		for k, v := range p.Sections {
			sections[k] = v
		}
		target.Approved = *edit.Approved
		sections[edit.SectionKey] = target
		p.Sections = sections
		return p, nil, true, nil
	}

	content := edit
	content.Approved = nil
	out = applySectionEdit(p, content)
	// An edit can rewrite other sections too (coverage_trend and investment
	// are derived from each other), so compare every section.
	for _, key := range SectionKeys {
		before, ok := p.Sections[key]
		if !ok || !before.Approved {
			continue
		}
		after := out.Sections[key]
		same, err := sameContent(before, after)
		if err != nil {
			return Pack{}, nil, false, err
		}
		if !same || (key == edit.SectionKey && edit.Approved != nil && !*edit.Approved) {
			after.Approved = false
			out.Sections[key] = after
			reset = append(reset, key)
		}
	}
	return out, reset, true, nil
}

// SectionHash names the content an approval of sec would cover: everything
// sameContent compares.
func SectionHash(sec Section) string {
	sec.Approved = false
	return approvalreset.Hash("board_pack_section", sec)
}

// changesContent reports whether edit's text or inputs differ from sec.
func changesContent(sec Section, edit SectionEdit) (bool, error) {
	after := sec
	if edit.OverrideText != nil {
		after.OverrideText = *edit.OverrideText
	}
	if edit.Inputs != nil {
		applyInputs(&after, edit.Inputs)
	}
	same, err := sameContent(sec, after)
	return !same, err
}

// sameContent compares two sections ignoring the approval flag.
func sameContent(a, b Section) (bool, error) {
	a.Approved, b.Approved = false, false
	aj, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(aj, bj), nil
}
