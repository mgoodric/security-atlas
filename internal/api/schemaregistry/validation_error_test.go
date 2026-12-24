package schemaregistry

import (
	"bytes"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestViolations_NameFieldAndRule(t *testing.T) {
	const marked = "zz-marked-7f3a"
	for name, tc := range map[string]struct{ schema, payload, want string }{
		"pattern":    {`{"properties":{"a":{"type":"string","pattern":"^ok-"}}}`, `{"a":"` + marked + `"}`, "at '/a': does not match pattern '^ok-'"},
		"format":     {`{"properties":{"a":{"type":"string","format":"email"}}}`, `{"a":"` + marked + `"}`, "at '/a': format: not a valid email"},
		"enum":       {`{"properties":{"a":{"enum":["x","y"]}}}`, `{"a":"` + marked + `"}`, "at '/a': enum: want one of [x y]"},
		"const":      {`{"properties":{"a":{"const":"x"}}}`, `{"a":"` + marked + `"}`, "at '/a': const: want x"},
		"type":       {`{"properties":{"a":{"type":"integer"}}}`, `{"a":"` + marked + `"}`, "at '/a': type: want integer"},
		"maximum":    {`{"properties":{"a":{"maximum":5}}}`, `{"a":918273}`, "at '/a': maximum: want 5"},
		"length":     {`{"properties":{"a":{"maxLength":2}}}`, `{"a":"` + marked + `"}`, "at '/a': maxLength: want 2"},
		"required":   {`{"required":["b"]}`, `{"a":"` + marked + `"}`, "at '': missing property 'b'"},
		"additional": {`{"additionalProperties":false}`, `{"` + marked + `":1}`, "at '': additionalProperties"},
		"names":      {`{"propertyNames":{"maxLength":2}}`, `{"` + marked + `":1}`, "at '': propertyNames failed"},
		"anyOf":      {`{"properties":{"a":{"anyOf":[{"type":"integer"},{"items":{"const":"x"},"type":"array"}]}}}`, `{"a":["` + marked + `"]}`, "at '/a/0': const: want x"},
	} {
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.schema))
		if err != nil {
			t.Fatalf("%s: schema: %v", name, err)
		}
		c := jsonschema.NewCompiler()
		c.AssertFormat()
		if err := c.AddResource("mem://s", doc); err != nil {
			t.Fatalf("%s: add: %v", name, err)
		}
		compiled, err := c.Compile("mem://s")
		if err != nil {
			t.Fatalf("%s: compile: %v", name, err)
		}
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader([]byte(tc.payload)))
		if err != nil {
			t.Fatalf("%s: payload: %v", name, err)
		}
		verr := compiled.Validate(v)
		if verr == nil {
			t.Fatalf("%s: payload was accepted", name)
		}
		got := violations(verr)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q lacks %q", name, got, tc.want)
		}
		if strings.Contains(got, marked) || strings.Contains(got, "918273") {
			t.Errorf("%s: carries the value: %q", name, got)
		}
	}
}
