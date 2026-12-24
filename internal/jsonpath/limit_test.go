package jsonpath_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PaesslerAG/gval"

	"github.com/mgoodric/security-atlas/internal/jsonpath"
)

// #3263: a walk over one large document ends close to the context's deadline.
// Without the checks in this copy, this path runs for far longer than the test
// allows.
func TestEvaluate_StopsAtTheDeadline(t *testing.T) {
	t.Parallel()
	var doc any
	if err := json.Unmarshal([]byte(strings.Repeat("[", 5000)+strings.Repeat("]", 5000)), &doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{`$..*..*`, `$..*[?(@..*)]`} {
		eval, err := jsonpath.New(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		start := time.Now()
		v, err := eval(ctx, doc)
		cancel()
		if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || v != nil || took > 2*time.Second {
			t.Errorf("%s: err = %v after %s", path, err, took)
		}
	}
}

// The results of github.com/PaesslerAG/jsonpath v0.1.1, recorded from the
// module itself before it was removed. The copied upstream tests cover the rest.
func TestEvaluate_SameResultsAsUpstream(t *testing.T) {
	t.Parallel()
	var doc any
	if err := json.Unmarshal([]byte(`{"ok":true,"n":3,"name":"x","checks":[{"passed":true,"id":"a","tags":["p"]},{"passed":false,"id":"b","tags":[]}],"nested":{"deep":{"ok":false}}}`), &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, want string
		fails      bool
	}{
		{`$.ok`, `true`, false},
		{`$.n`, `3`, false},
		{`$.missing`, `null`, true},
		{`$.checks[0].id`, `"a"`, false},
		{`$.checks[-1:].id`, `["b"]`, false},
		{`$.checks[0:2].id`, `["a","b"]`, false},
		{`$.checks[0,1].id`, `["a","b"]`, false},
		{`$.checks[*].passed`, `[true,false]`, false},
		{`$.checks[?(@.passed==true)]`, `[{"id":"a","passed":true,"tags":["p"]}]`, false},
		{`$.checks[?(@.passed==true)].id`, `["a"]`, false},
		{`$..ok`, `[true,false]`, false},
		{`$..id`, `["a","b"]`, false},
		{`$.checks..tags[*]`, `["p"]`, false},
		{`$.nested.deep.ok`, `false`, false},
		{`$["name"]`, `"x"`, false},
		{`$.checks[?(@.id=="zz")]`, `[]`, false},
	} {
		eval, err := jsonpath.New(c.path)
		if err != nil {
			t.Fatal(c.path, err)
		}
		v, err := eval(context.Background(), doc)
		got, _ := json.Marshal(v)
		// `..` visits a map in no fixed order, so compare as sets there.
		if (err != nil) != c.fails || !sameElements(string(got), c.want) {
			t.Errorf("%s = %s, %v; want %s", c.path, got, err, c.want)
		}
	}
}

func sameElements(got, want string) bool {
	if got == want {
		return true
	}
	var a, b []any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for i := range a {
		x, _ := json.Marshal(a[i])
		y, _ := json.Marshal(b[i])
		seen[string(x)]++
		seen[string(y)]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// A walk cut short while building an object is an error, not a shorter object.
func TestEvaluate_PlaceholderWalkCutShortIsAnError(t *testing.T) {
	t.Parallel()
	eval, err := gval.Full(jsonpath.PlaceholderExtension()).NewEvaluable(`{#0: $[:]}`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := eval(ctx, []any{1.0, 2.0}); !errors.Is(err, context.Canceled) || v != nil {
		t.Errorf("v = %v, err = %v; want %v", v, err, context.Canceled)
	}
}
