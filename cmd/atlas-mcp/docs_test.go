package main

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/mgoodric/security-atlas/internal/authz"
)

// Both guides' tool tables name exactly the tools the server offers.
func TestDocsListEveryTool(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../internal/mcp/testdata/tools.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, tool := range golden.Tools {
		want = append(want, tool.Name)
	}
	slices.Sort(want)
	// A tool table row: | `name` | ...
	row := regexp.MustCompile("(?m)^\\| `([a-z]+(?:_[a-z]+)+)` +\\|")
	for _, path := range []string{"README.md", "../../docs-site/docs/mcp.md"} {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range row.FindAllStringSubmatch(string(doc), -1) {
			// The guide's role table has rows of the same shape.
			if authz.IsCanonical(authz.Role(m[1])) {
				continue
			}
			got = append(got, m[1])
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, want) {
			t.Errorf("%s lists %v; the server offers %v", path, got, want)
		}
	}
}
