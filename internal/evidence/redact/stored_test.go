package redact_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mgoodric/security-atlas/internal/evidence/redact"
)

type rulesStub struct {
	rules []string
	err   error
}

func (s rulesStub) RedactionRulesFor(context.Context, string, string, string) ([]string, error) {
	return s.rules, s.err
}

func TestCurrent(t *testing.T) {
	one := rulesStub{rules: []string{"$.a"}}
	for name, tc := range map[string]struct {
		lookup        rulesStub
		kind, payload string
		want          string
		refused       bool
	}{
		"redacted":       {one, "k", `{"a":"v"}`, redact.Marker, false},
		"no rules":       {rulesStub{}, "k", `{"a":"v"}`, `{"a":"v"}`, false},
		"lookup failed":  {rulesStub{err: errors.New("down")}, "k", `{"a":"v"}`, "", true},
		"no kind":        {one, "", `{"a":"v"}`, "", true},
		"not an object":  {one, "k", `[1]`, `[1]`, false},
		"broken object":  {one, "k", `{"a":`, "", true},
		"malformed rule": {rulesStub{rules: []string{"a"}}, "k", `{"a":"v"}`, "", true},
	} {
		got, err := redact.Current(context.Background(), tc.lookup, "t", tc.kind, "1.0.0", []byte(tc.payload))
		if (err != nil) != tc.refused {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		// protojson spaces its output unpredictably, and may escape "<".
		out := strings.ReplaceAll(strings.ReplaceAll(string(got), " ", ""), `\u003c`, "<")
		out = strings.ReplaceAll(out, `\u003e`, ">")
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}
