package schemaregistry

// What a refused payload is told. The error reaches the append-only audit
// log, server logs and a proposal's approver, so it names the field and the
// rule and never the value: the library's own messages quote it.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// maxViolations bounds the reason stored for one payload.
const maxViolations = 10

// violations is err as "at '<field path>': <rule>" lines.
func violations(err error) string {
	var root *jsonschema.ValidationError
	if !errors.As(err, &root) {
		return "payload does not match the schema"
	}
	var out []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		// A property-name failure's causes describe the name itself.
		if _, names := e.ErrorKind.(*kind.PropertyNames); !names && len(e.Causes) > 0 {
			for _, c := range e.Causes {
				walk(c)
			}
			return
		}
		line := fmt.Sprintf("at '%s': %s", pointer(e.InstanceLocation), rule(e.ErrorKind))
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	walk(root)
	slices.Sort(out)
	if n := len(out); n > maxViolations {
		out = append(out[:maxViolations], fmt.Sprintf("and %d more", n-maxViolations))
	}
	return strings.Join(out, "; ")
}

func pointer(location []string) string {
	var b strings.Builder
	for _, part := range location {
		b.WriteByte('/')
		b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(part))
	}
	return b.String()
}

// rule says what the schema wants. Only fields that come from the schema are
// read; a kind not listed is named by its keyword.
func rule(k jsonschema.ErrorKind) string {
	number := func(name string, want interface{ Float64() (float64, bool) }) string {
		f, _ := want.Float64()
		return fmt.Sprintf("%s: want %v", name, f)
	}
	switch k := k.(type) {
	case *kind.Required:
		return "missing property " + quotedList(k.Missing)
	case *kind.DependentRequired:
		return "dependentRequired: missing property " + quotedList(k.Missing)
	case *kind.Dependency:
		return "dependency: missing property " + quotedList(k.Missing)
	case *kind.Type:
		return "type: want " + strings.Join(k.Want, " or ")
	case *kind.Enum:
		return fmt.Sprintf("enum: want one of %v", k.Want)
	case *kind.Const:
		return fmt.Sprintf("const: want %v", k.Want)
	case *kind.Format:
		return "format: not a valid " + k.Want
	case *kind.Pattern:
		return fmt.Sprintf("does not match pattern '%s'", k.Want)
	case *kind.MinLength:
		return fmt.Sprintf("minLength: want %d", k.Want)
	case *kind.MaxLength:
		return fmt.Sprintf("maxLength: want %d", k.Want)
	case *kind.MinItems:
		return fmt.Sprintf("minItems: want %d", k.Want)
	case *kind.MaxItems:
		return fmt.Sprintf("maxItems: want %d", k.Want)
	case *kind.MinProperties:
		return fmt.Sprintf("minProperties: want %d", k.Want)
	case *kind.MaxProperties:
		return fmt.Sprintf("maxProperties: want %d", k.Want)
	case *kind.Minimum:
		return number("minimum", k.Want)
	case *kind.Maximum:
		return number("maximum", k.Want)
	case *kind.ExclusiveMinimum:
		return number("exclusiveMinimum", k.Want)
	case *kind.ExclusiveMaximum:
		return number("exclusiveMaximum", k.Want)
	case *kind.MultipleOf:
		return number("multipleOf", k.Want)
	// The names refused here are the caller's own.
	case *kind.AdditionalProperties:
		return "additionalProperties: a property the schema does not take"
	}
	if path := k.KeywordPath(); len(path) > 0 {
		return path[0] + " failed"
	}
	return "not allowed by the schema"
}

func quotedList(names []string) string {
	return "'" + strings.Join(names, "', '") + "'"
}
