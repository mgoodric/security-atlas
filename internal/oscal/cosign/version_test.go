package cosign

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheckSignVersion(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		out     string
		err     error
		refused bool
	}{
		"the minimum":                      {out: `{"gitVersion":"v3.1.7"}`},
		"a later patch":                    {out: `{"gitVersion":"v3.1.10"}`},
		"a later minor":                    {out: `{"gitVersion":"v3.2.0"}`},
		"a later major":                    {out: `{"gitVersion":"v4.0.0"}`},
		"the patch before":                 {out: `{"gitVersion":"v3.1.6"}`, refused: true},
		"v3.0.6":                           {out: `{"gitVersion":"v3.0.6"}`, refused: true},
		"an older major":                   {out: `{"gitVersion":"v2.9.9"}`, refused: true},
		"a development build":              {out: `{"gitVersion":"devel"}`},
		"a pseudo-version":                 {out: `{"gitVersion":"v3.0.0-20260101120000-0123456789ab"}`},
		"a pseudo-version after a release": {out: `{"gitVersion":"v3.0.7-0.20260101120000-0123456789ab+dirty"}`},
		"no JSON":                          {out: "GitVersion: v3.0.6"},
		"no answer":                        {err: errors.New("exit status 1")},
	} {
		c := New(withRunner(runnerFunc(func(context.Context, string, []string, []byte, ...string) ([]byte, []byte, error) {
			return []byte(tc.out), nil, tc.err
		})))
		err := c.checkSignVersion(context.Background())
		if got := errors.Is(err, ErrSignFailed); got != tc.refused || (!tc.refused && err != nil) {
			t.Errorf("%s: err = %v, want refused %v", name, err, tc.refused)
		}
		if tc.refused && !strings.Contains(err.Error(), "v3.1.7 or later") {
			t.Errorf("%s: err = %v, want it to name the version needed", name, err)
		}
	}
}

// Both signing paths refuse an old cosign before they sign, and a Client asks
// once.
func TestSign_ChecksTheVersionOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version, asked, signed := "v3.0.6", 0, 0
	c := New(withRunner(runnerFunc(func(_ context.Context, _ string, _ []string, _ []byte, args ...string) ([]byte, []byte, error) {
		if args[0] == "version" {
			asked++
			return []byte(`{"gitVersion":"` + version + `"}`), nil, nil
		}
		signed++
		return nil, []byte("stop here"), errors.New("exit status 1")
	})))
	keyless := KeylessSignParams{Blob: []byte("b"), IdentityToken: "t", FulcioURL: testFulcio, RekorURL: testRekor}
	_, errKMS := c.SignBlob(ctx, "awskms:///alias/k", []byte("b"))
	_, errKeyless := c.SignBlobKeyless(ctx, keyless)
	for _, err := range []error{errKMS, errKeyless} {
		if !errors.Is(err, ErrSignFailed) || !strings.Contains(err.Error(), "too old to sign") {
			t.Errorf("err = %v, want the version refusal", err)
		}
	}
	if signed != 0 {
		t.Errorf("cosign ran %d signing steps after refusing the version", signed)
	}
	version, asked = "v3.1.7", 0
	for range 2 {
		_, _ = c.SignBlob(ctx, "awskms:///alias/k", []byte("b"))
	}
	if asked != 1 || signed != 2 {
		t.Errorf("asked %d times and ran %d signing steps, want 1 and 2", asked, signed)
	}
}
