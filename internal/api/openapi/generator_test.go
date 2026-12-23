// Slice 140 — unit tests for the OpenAPI 3.1 spec generator.
//
// The generator is pure-Go (no external network, no DB) and reads
// the static RouteSpecs slice declared in routes.go. Tests cover:
//
//   - Determinism (P0: two runs produce byte-identical output —
//     load-bearing for the BLOCKING drift-detect CI guard).
//   - Every route emitted carries a `security` field (slice 140 P0-A1).
//   - Internal routes carry `x-internal: true` (slice 140 P0-A3).
//   - Spec validates against the OpenAPI 3.1 surface invariants
//     the generator owns (top-level openapi version, paths shape).
//   - Spec file ≤ 500 KB after emission (P0-A5).

package openapi

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestGenerateDeterministic is the load-bearing test for the
// BLOCKING drift-detect CI guard. Two back-to-back Generate calls
// against the same RouteSpecs MUST produce byte-identical output.
//
// If this test fails, the drift-detect CI job becomes flaky and the
// merge-blocking discipline collapses.
func TestGenerateDeterministic(t *testing.T) {
	var first, second bytes.Buffer
	if err := Generate(&first, RouteSpecs); err != nil {
		t.Fatalf("first Generate: %v", err)
	}
	if err := Generate(&second, RouteSpecs); err != nil {
		t.Fatalf("second Generate: %v", err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatalf("Generate is not deterministic; two runs produced different output")
	}
}

// TestEverySpecRouteHasSecurity enforces slice 140 P0-A1: no operation
// ships with an empty `security` block unless the route's Tier is
// explicitly "none" (the genuinely-public set: /health, /ready, /metrics,
// /v1/version, /v1/install-state, /v1/calendar.ics, /auth/*).
func TestEverySpecRouteHasSecurity(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	for _, r := range RouteSpecs {
		if r.Tier == "none" {
			continue
		}
		// We can't trivially parse YAML in this test without adding
		// a dep; instead assert the security key appears under the
		// route entry. The generator format is stable.
		op := opMarker(r)
		if !strings.Contains(yaml, op) {
			t.Fatalf("route %s %s not present in generated spec", r.Method, r.Path)
		}
	}
	// Counting check: every non-"none" route emits a `security:` block.
	wantSecurityBlocks := 0
	for _, r := range RouteSpecs {
		if r.Tier != "none" {
			wantSecurityBlocks++
		}
	}
	if got := strings.Count(yaml, "      security:"); got != wantSecurityBlocks {
		t.Fatalf("security blocks: got=%d want=%d (one per non-public operation)",
			got, wantSecurityBlocks)
	}
}

// TestInternalRoutesCarryExtension enforces slice 140 P0-A3: internal
// endpoints carry `x-internal: true`. The Redoc UI's filter relies on
// this extension to exclude them from the public render.
func TestInternalRoutesCarryExtension(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	wantInternal := 0
	for _, r := range RouteSpecs {
		if r.Internal {
			wantInternal++
		}
	}
	if got := strings.Count(yaml, "      x-internal: true"); got != wantInternal {
		t.Fatalf("x-internal markers: got=%d want=%d", got, wantInternal)
	}
}

// TestSpecHeader enforces the top-level OpenAPI 3.1 invariants the
// generator owns: openapi version, info block, three security schemes,
// and tags.
func TestSpecHeader(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	for _, want := range []string{
		"openapi: 3.1.0",
		"info:",
		"  title: security-atlas REST API",
		"components:",
		"  securitySchemes:",
		"    bearer:",
		"    adminBearer:",
	} {
		if !strings.Contains(yaml, want) {
			t.Errorf("spec missing required marker: %q", want)
		}
	}
}

// TestSpecSizeUnderBudget enforces slice 140 P0-A5: spec file ≤ 500 KB.
// The generator is the gatekeeper — if a future change blows the
// budget (e.g. someone adds enormous inline examples), this test
// catches it before merge.
func TestSpecSizeUnderBudget(t *testing.T) {
	const budget = 500 * 1024
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if out.Len() > budget {
		t.Fatalf("generated spec is %d bytes; budget is %d (P0-A5)", out.Len(), budget)
	}
}

// TestNeutralExamples enforces slice 140 P0-A4: no vendor prefixes,
// real emails, or real tenant names in example values. The generator
// itself emits no examples (operation-level body schemas + examples
// are a follow-on slice), but the test pins the property so a future
// generator extension cannot regress it.
func TestNeutralExamples(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	// Patterns that, if present, would indicate a non-neutral example.
	// These are illustrative — the generator does not currently emit
	// examples at all, so this is a forward-looking guard.
	forbidden := []string{
		"@mgoodric",
		"@gmail.com",
		"@anthropic.com",
		"sk_live_",
		"mgoodric.com",
	}
	for _, pat := range forbidden {
		if strings.Contains(yaml, pat) {
			t.Errorf("spec contains non-neutral example token %q (P0-A4)", pat)
		}
	}
}

// TestParsedSummariesMatchRouteSpecs parses the generated YAML the way
// every consumer does (a real YAML parser) and compares each operation's
// summary to its RouteSpecs source, and that every RouteSpecs operation
// is present (backs AC-4 from the generator side; the drift-detect
// script enforces the reverse direction). A plain-scalar summary containing
// " #" is read as a comment by a parser and silently truncated; the
// generator-vs-committed-file drift check cannot see that.
func TestParsedSummariesMatchRouteSpecs(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Summary string `yaml:"summary"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("generated spec is not valid YAML: %v", err)
	}
	for _, r := range RouteSpecs {
		op, ok := doc.Paths[r.Path][strings.ToLower(r.Method)]
		if !ok {
			t.Errorf("parsed spec missing %s %s", r.Method, r.Path)
			continue
		}
		if op.Summary != r.Summary {
			t.Errorf("%s %s: parsed summary %q != source %q", r.Method, r.Path, op.Summary, r.Summary)
		}
	}
}

// TestYAMLSafeRoundTrips asserts yamlSafe output parses back to the
// input for each plain-scalar hazard.
func TestYAMLSafeRoundTrips(t *testing.T) {
	cases := []string{
		"refused by v2 since #2490) is refused (422)",
		"a #b", "a\t#b", "key: value", "ends with:", "# leading",
		"- dash", "", " pad", "pad ", "true", "No", "null", "~",
		"123", "1.5", ".inf", "+1", "quote \" and \\ slash",
		"line\nbreak", "tab\there", "ctrl\x01char", "unicode — ok #1",
		"plain summary with no hazards", "issue#123 is fine", "50% done",
		"=", "<<", "next\u0085line", "ls sep", "ps sep",
		"c1\u0080\u009fend", "bom\ufeffmid", "nc\ufffe\uffff", "lit \ufffd ok",
	}
	for _, in := range cases {
		// Decode to a node, not a string field: a scalar that resolved to
		// a bool, null or number would still coerce into a string field
		// and hide the bug. The tag must be !!str.
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte("k: "+yamlSafe(in)+"\n"), &doc); err != nil {
			t.Errorf("%q: yamlSafe output %q does not parse: %v", in, yamlSafe(in), err)
			continue
		}
		val := doc.Content[0].Content[1]
		if val.Tag != "!!str" {
			t.Errorf("%q: parsed as %s, want !!str (via %q)", in, val.Tag, yamlSafe(in))
		}
		if val.Value != in {
			t.Errorf("%q: round-tripped to %q via %q", in, val.Value, yamlSafe(in))
		}
	}
}

// TestYAMLSafeInvalidUTF8 asserts invalid UTF-8 is quoted and each bad
// byte becomes U+FFFD, since YAML cannot carry it.
func TestYAMLSafeInvalidUTF8(t *testing.T) {
	in := "bad\xffbyte\xc3"
	if !needsYAMLQuoting(in) {
		t.Fatal("invalid UTF-8 must be quoted")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("k: "+yamlSafe(in)+"\n"), &doc); err != nil {
		t.Fatalf("does not parse: %v", err)
	}
	if got, want := doc.Content[0].Content[1].Value, "bad\ufffdbyte\ufffd"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// TestNeedsYAMLQuoting pins the decision directly, independent of any
// one YAML parser's resolution rules (yaml.v3 resolves "No" as a string
// but other consumers read it as a bool).
func TestNeedsYAMLQuoting(t *testing.T) {
	for _, in := range []string{"a #b", "x: y", "true", "No", "123", ".inf", "=", "\u0085", "\ufeffx"} {
		if !needsYAMLQuoting(in) {
			t.Errorf("needsYAMLQuoting(%q) = false", in)
		}
	}
	if needsYAMLQuoting("issue#123 is fine") {
		t.Errorf("needsYAMLQuoting over-quotes an inline # with no preceding space")
	}
}

// TestParameterExtraction verifies that path placeholders ({id},
// {kind}, etc.) are extracted into per-operation `parameters` entries
// with `in: path` + `required: true`.
func TestParameterExtraction(t *testing.T) {
	specRoute := RouteSpec{
		Method:  "GET",
		Path:    "/v1/decisions/{id}/links/{kind}/{targetID}",
		Tag:     "decisions",
		Tier:    "bearer",
		Summary: "GET /v1/decisions/{id}/links/{kind}/{targetID}",
	}
	var out bytes.Buffer
	if err := Generate(&out, []RouteSpec{specRoute}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	for _, name := range []string{"id", "kind", "targetID"} {
		if !strings.Contains(yaml, "name: "+name) {
			t.Errorf("spec missing path parameter %q", name)
		}
	}
}

func TestSoAExportOperationDocumentsContract(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	start := strings.Index(yaml, "  /v1/framework-scopes/applicability/export:")
	if start < 0 {
		t.Fatal("spec missing /v1/framework-scopes/applicability/export")
	}
	op := yaml[start:]
	if end := strings.Index(op[1:], "\n  /"); end >= 0 {
		op = op[:end+1]
	}
	for _, want := range []string{
		"        - name: framework_version",
		"        - name: format",
		"            enum: [csv, xlsx]",
		"        - name: revision",
		"        - name: as_of",
		"            format: date-time",
		"            text/csv:",
		"            application/vnd.openxmlformats-officedocument.spreadsheetml.sheet:",
		"current\n            control results",
	} {
		if !strings.Contains(op, want) {
			t.Errorf("SoA export contract missing marker: %q", want)
		}
	}
}

func TestSearchOperationDocumentsContract(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	for _, want := range []string{
		"  /v1/search:",
		"        - name: q",
		"          in: query",
		"            minLength: 2",
		"        - name: types",
		"            pattern: \"^(controls|risks|policies|evidence|anchors)(,(controls|risks|policies|evidence|anchors))*$\"",
		"        - name: limit",
		"            maximum: 50",
		"        \"200\":",
		"                $ref: \"#/components/schemas/SearchResponse\"",
		"    SearchResponse:",
		"      required: [hits, count, groups, partial_types]",
		"    SearchGroup:",
		"    SearchHit:",
		"          enum: [controls, risks, policies, evidence, anchors]",
		"        relevance_score:",
	} {
		if !strings.Contains(yaml, want) {
			t.Errorf("search contract missing marker: %q", want)
		}
	}
}

func TestSchemaRegistryReadDocumentsUnavailableContract(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	yaml := out.String()
	for _, want := range []string{
		"  /v1/schemas:",
		"  /v1/schemas/{kind}/{semver}:",
		"        \"503\":",
		"            Retry-After:",
		"                $ref: \"#/components/schemas/SchemaRegistryUnavailableError\"",
		"    SchemaRegistryUnavailableError:",
		"          enum: [schema_registry_unavailable]",
		"        request_id:",
		"        internal error detail.",
	} {
		if !strings.Contains(yaml, want) {
			t.Errorf("schema-registry unavailable contract missing marker: %q", want)
		}
	}
}

// opMarker returns a stable substring uniquely identifying a route in
// the YAML output. Used by the security-block presence test.
func opMarker(r RouteSpec) string {
	return "summary: " + yamlSafe(r.Summary)
}
