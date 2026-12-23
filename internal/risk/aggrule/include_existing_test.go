package aggrule

import "testing"

// TestIsIncludeExisting covers the mark an include_existing evaluation
// writes into a meta-risk's inherent_score (#3134).
func TestIsIncludeExisting(t *testing.T) {
	cases := map[string]struct {
		in   string
		want bool
	}{
		"marked":    {`{"include_existing":true}`, true},
		"false":     {`{"include_existing":false}`, false},
		"absent":    {`{"rule_generated":true}`, false},
		"malformed": {`not json`, false},
		"empty":     {``, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := isIncludeExisting([]byte(c.in)); got != c.want {
				t.Fatalf("isIncludeExisting(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}
