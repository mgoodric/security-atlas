package board

import "testing"

// #3344: a finding is named by the own ID stamped on it, else the UUID.
func TestFindingControl(t *testing.T) {
	t.Parallel()
	if got := findingControl(Finding{ControlID: "u"}); got != "u" {
		t.Errorf("no own ID: %q", got)
	}
	if got := findingControl(Finding{ControlID: "u", OrgControlID: "ACME-21"}); got != "ACME-21" {
		t.Errorf("own ID: %q", got)
	}
}
