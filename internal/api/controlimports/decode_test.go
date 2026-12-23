package controlimports

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/controlimport"
)

func TestReadClearAnswers(t *testing.T) {
	t.Parallel()
	read := func(body string) (int, error) {
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		answers, err := readClearAnswers(dec)
		return len(answers), err
	}
	empties := func(n int) string { return `{"answers":[` + strings.TrimSuffix(strings.Repeat("{},", n), ",") }

	for body, want := range map[string]int{
		"":                             0,
		"null":                         0,
		"{}":                           0,
		`{"answers":null}`:             0,
		`{"answers":[{"row_id":"r"}]}`: 1,
		empties(controlimport.MaxClearAnswers) + "]}": controlimport.MaxClearAnswers,
	} {
		if got, err := read(body); err != nil || got != want {
			t.Errorf("read %.40q = %d, %v; want %d", body, got, err, want)
		}
	}

	// It stops at the first answer past the cap: the broken tail is never read.
	if _, err := read(empties(controlimport.MaxClearAnswers+1) + ",!!!"); !errors.Is(err, errTooManyAnswers) {
		t.Errorf("past the cap = %v, want errTooManyAnswers", err)
	}
	for _, body := range []string{"[]", `{"other":1}`, `{"answers":{}}`, `{"answers":[{"nope":1}]}`, `{"answers":[`, `{"answers":[]`} {
		if _, err := read(body); err == nil {
			t.Errorf("read %q: no error", body)
		}
	}
}
