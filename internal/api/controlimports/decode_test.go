package controlimports

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/controlimport"
	"github.com/mgoodric/security-atlas/internal/tenancy"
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

type recordingDecisions struct {
	controlimport.DecisionStore
	calls int
}

func (d *recordingDecisions) ApproveClear(context.Context, controlimport.ApproveClearInput) (controlimport.ApproveClearResult, error) {
	d.calls++
	return controlimport.ApproveClearResult{}, nil
}

// #3396: a body that could be read two ways is refused before anything is
// approved, with a message that says what is wrong with it.
func TestApproveClearRefusesAmbiguousBodies(t *testing.T) {
	t.Parallel()
	const (
		one   = `{"row_id":"r","scf_id":"IAC-06","anchor_fit":"exact"}`
		body  = `{"answers":[` + one + `]}`
		twice = "answers is given twice; send it once"
		null  = "answers[1] is null; send an object for each row"
		after = "there is text after the JSON object; send the object alone"
	)
	ctx, err := tenancy.WithTenant(context.Background(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	ctx = authctx.WithCredential(ctx, credstore.Credential{ID: "key_1", UserID: uuid.NewString()})

	for _, tc := range []struct{ name, body, want string }{
		{"answers twice", `{"answers":[` + one + `],"answers":[` + one + `]}`, twice},
		{"answers twice, first null", `{"answers":null,"answers":[` + one + `]}`, twice},
		{"answers twice, first empty", `{"answers":[],"answers":[` + one + `]}`, twice},
		{"answers twice, other case", `{"Answers":[` + one + `],"answers":[]}`, twice},
		{"null element", `{"answers":[` + one + `,null]}`, null},
		{"a second object", body + `{}`, after},
		{"junk", body + ` x`, after},
		{"a stray brace", body + `}`, after},
		{"junk after null", `null x`, after},
		{"trailing whitespace", body + " \r\n\t", ""},
	} {
		store := &recordingDecisions{}
		r := chi.NewRouter()
		New(nil).WithDecisions(store).RegisterRoutes(r)
		req := httptest.NewRequest(http.MethodPost,
			"/v1/controls/imports/"+uuid.NewString()+"/approve-clear", strings.NewReader(tc.body)).WithContext(ctx)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		if tc.want == "" {
			if w.Code != http.StatusOK || store.calls != 1 {
				t.Errorf("%s = %d %s, %d calls; want 200 and 1 call", tc.name, w.Code, w.Body, store.calls)
			}
			continue
		}
		var got struct{ Error string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if w.Code != http.StatusBadRequest || got.Error != tc.want || store.calls != 0 {
			t.Errorf("%s = %d %q, %d calls; want 400 %q and no call", tc.name, w.Code, got.Error, store.calls, tc.want)
		}
	}
}

// Text after the object that runs past the limit is still a 413.
func TestApproveClearTrailingTextOverTheLimit(t *testing.T) {
	t.Parallel()
	dec := boundedDecoder(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"+strings.Repeat(" ", 64))), 16)
	var tooLarge *http.MaxBytesError
	if _, err := readClearAnswers(dec); !errors.As(err, &tooLarge) {
		t.Errorf("err = %v, want *http.MaxBytesError", err)
	}
}
