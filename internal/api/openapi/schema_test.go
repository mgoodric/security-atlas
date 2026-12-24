package openapi

import (
	"bytes"
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"gopkg.in/yaml.v3"
)

type schemaHazardKeys struct {
	On    string `json:"on"`
	Null  string `json:"null"`
	Num   string `json:"1"`
	Colon string `json:"a: b"`
	Hash  string `json:"a #b"`
	Mode  string `json:"mode"`
}

// TestParsedSchemaKeysAndEnumsAreStrings parses the generated components
// with a real YAML parser and asserts every property key, required name
// and enum value is a !!str. A plain `on`, `null`, `1` or `.inf` is read
// as a bool, null or number by yaml.v3, js-yaml and PyYAML, and `: ` or
// ` #` in a key breaks the parse; the drift check cannot see either.
func TestParsedSchemaKeysAndEnumsAreStrings(t *testing.T) {
	enumVals := []string{"on", "no", "null", "1", ".inf", "a: b", "a #b", "plain"}
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaHazardKeys{})}},
		[]SchemaEnum{{Schema: "schemaHazardKeys", Field: "mode", Values: enumVals}})
	var buf bytes.Buffer
	if err := writeSchemaComponents(&buf); err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("components:\n  schemas:\n"+buf.String()), &doc); err != nil {
		t.Fatalf("generated components are not valid YAML: %v\n%s", err, buf.String())
	}
	schemas := yamlMapValue(yamlMapValue(doc.Content[0], "components"), "schemas")
	sch := yamlMapValue(schemas, "schemaHazardKeys")
	props := yamlMapValue(sch, "properties")
	var keys []string
	for i := 0; i < len(props.Content); i += 2 {
		k := props.Content[i]
		if k.Tag != "!!str" {
			t.Errorf("property key %q parsed as %s, want !!str", k.Value, k.Tag)
		}
		keys = append(keys, k.Value)
		// yaml.v3 reads on/no as strings (YAML 1.2), but js-yaml and
		// PyYAML (1.1) read them as bools, so the tag alone does not
		// prove the quoting. Assert the scalar is written quoted.
		if (k.Value == "on" || k.Value == "null" || k.Value == "1") && !yamlQuoted(k) {
			t.Errorf("property key %q is written plain; a YAML 1.1 parser would not read it as a string", k.Value)
		}
	}
	if want := "on,null,1,a: b,a #b,mode"; strings.Join(keys, ",") != want {
		t.Errorf("property keys round-tripped to %q, want %q", strings.Join(keys, ","), want)
	}
	req := yamlMapValue(sch, "required").Content
	if len(req) != 6 {
		t.Errorf("required has %d names, want 6", len(req))
	}
	for _, n := range req {
		if n.Tag != "!!str" {
			t.Errorf("required name %q parsed as %s, want !!str", n.Value, n.Tag)
		}
		if (n.Value == "on" || n.Value == "null" || n.Value == "1") && !yamlQuoted(n) {
			t.Errorf("required name %q is written plain; a YAML 1.1 parser would not read it as a string", n.Value)
		}
	}
	var got []string
	for _, v := range yamlMapValue(yamlMapValue(props, "mode"), "enum").Content {
		if v.Tag != "!!str" {
			t.Errorf("enum value %q parsed as %s, want !!str", v.Value, v.Tag)
		}
		got = append(got, v.Value)
		if (v.Value == "on" || v.Value == "no") && !yamlQuoted(v) {
			t.Errorf("enum value %q is written plain; a YAML 1.1 parser would read it as a bool", v.Value)
		}
	}
	if strings.Join(got, "|") != strings.Join(enumVals, "|") {
		t.Errorf("enum values round-tripped to %q, want %q", got, enumVals)
	}
}

func yamlQuoted(n *yaml.Node) bool {
	return n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0
}

// TestParsedRealSchemasKeysAndEnumsAreStrings walks the schemas Generate
// writes for the real RouteSpecs and asserts every property key, required
// name and enum item is a !!str.
func TestParsedRealSchemasKeysAndEnumsAreStrings(t *testing.T) {
	var out bytes.Buffer
	if err := Generate(&out, RouteSpecs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("generated spec is not valid YAML: %v", err)
	}
	schemas := yamlMapValue(yamlMapValue(doc.Content[0], "components"), "schemas")
	if len(schemas.Content) == 0 {
		t.Fatal("generated spec has no components.schemas")
	}
	var nSchemas, nEnums, nRequired int
	for i := 0; i+1 < len(schemas.Content); i += 2 {
		nameNode, sch := schemas.Content[i], schemas.Content[i+1]
		name := nameNode.Value
		nSchemas++
		if nameNode.Tag != "!!str" {
			t.Errorf("schema name %q parsed as %s", name, nameNode.Tag)
		}
		props := yamlMapValue(sch, "properties")
		for j := 0; j+1 < len(props.Content); j += 2 {
			k, p := props.Content[j], props.Content[j+1]
			if k.Tag != "!!str" {
				t.Errorf("%s: property key %q parsed as %s", name, k.Value, k.Tag)
			}
			for _, e := range yamlMapValue(p, "enum").Content {
				nEnums++
				if e.Tag != "!!str" {
					t.Errorf("%s.%s: enum value %q parsed as %s", name, k.Value, e.Value, e.Tag)
				}
			}
		}
		for _, r := range yamlMapValue(sch, "required").Content {
			nRequired++
			if r.Tag != "!!str" {
				t.Errorf("%s: required name %q parsed as %s", name, r.Value, r.Tag)
			}
		}
	}
	// A walk that visits nothing proves nothing: fail if the spec ever
	// stops carrying enums or required names to check.
	if nEnums == 0 || nRequired == 0 {
		t.Fatalf("walk visited %d schemas, %d enum items, %d required names; want at least one of each", nSchemas, nEnums, nRequired)
	}
}

// null and on are legal Go type names that YAML 1.1 reads as a null and a
// bool when they are written as a plain components.schemas key.
type null struct {
	A string `json:"a"`
}

type on struct {
	A string `json:"a"`
}

type schemaHazardNames struct {
	N null `json:"n"`
	O on   `json:"o"`
}

func TestParsedSchemaComponentNamesAreQuoted(t *testing.T) {
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaHazardNames{})}}, nil)
	var buf bytes.Buffer
	if err := writeSchemaComponents(&buf); err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("components:\n  schemas:\n"+buf.String()), &doc); err != nil {
		t.Fatalf("generated components are not valid YAML: %v\n%s", err, buf.String())
	}
	schemas := yamlMapValue(yamlMapValue(doc.Content[0], "components"), "schemas")
	seen := map[string]bool{}
	for i := 0; i+1 < len(schemas.Content); i += 2 {
		k := schemas.Content[i]
		seen[k.Value] = true
		if k.Tag != "!!str" {
			t.Errorf("schema name %q parsed as %s, want !!str", k.Value, k.Tag)
		}
		if (k.Value == "null" || k.Value == "on") && !yamlQuoted(k) {
			t.Errorf("schema name %q is written plain", k.Value)
		}
	}
	for _, want := range []string{"null", "on", "schemaHazardNames"} {
		if !seen[want] {
			t.Errorf("schema %q missing from %v", want, seen)
		}
	}
}

func yamlMapValue(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return &yaml.Node{}
}

type schemaInner struct {
	Code string `json:"code"`
}

type schemaSample struct {
	ID       string            `json:"id"`
	Count    int64             `json:"count"`
	Ratio    float64           `json:"ratio"`
	Done     bool              `json:"done"`
	Tags     []string          `json:"tags"`
	Next     string            `json:"next,omitempty"`
	Labels   map[string]string `json:"labels"`
	Inner    schemaInner       `json:"inner"`
	MaybeRef *schemaInner      `json:"maybe_ref"`
	MaybeStr *string           `json:"maybe_str"`
	At       time.Time         `json:"at"`
	Skipped  string            `json:"-"`
	hidden   string            // unexported: encoding/json skips it, so must the schema
}

var _ = schemaSample{hidden: "never encoded"}

func withSchemas(t *testing.T, rs []ResponseSchema, enums []SchemaEnum) {
	t.Helper()
	prevR, prevE := ResponseSchemas, SchemaEnums
	ResponseSchemas, SchemaEnums = rs, enums
	t.Cleanup(func() { ResponseSchemas, SchemaEnums = prevR, prevE })
}

func TestSchemaComponentsReflectJSONTags(t *testing.T) {
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaSample{})}},
		[]SchemaEnum{{Schema: "schemaInner", Field: "code", Values: []string{"a", "b"}}})
	var buf bytes.Buffer
	if err := writeSchemaComponents(&buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{
		"    schemaInner:\n",
		"          enum:\n            - a\n            - b\n",
		"    schemaSample:\n",
		"      required:\n        - id\n        - count\n        - ratio\n        - done\n        - tags\n        - labels\n        - inner\n        - maybe_ref\n        - maybe_str\n        - at\n      additionalProperties: false\n",
		"        count:\n          type: integer\n",
		"        ratio:\n          type: number\n",
		"        done:\n          type: boolean\n",
		"        tags:\n          type: array\n          items:\n            type: string\n",
		"        labels:\n          type: object\n          additionalProperties:\n            type: string\n",
		"        inner:\n          $ref: \"#/components/schemas/schemaInner\"\n",
		"        maybe_ref:\n          oneOf:\n            - type: \"null\"\n            - $ref: \"#/components/schemas/schemaInner\"\n",
		"        maybe_str:\n          oneOf:\n            - type: \"null\"\n            - type: string\n",
		"        at:\n          type: string\n          format: date-time\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("schema missing %q in:\n%s", want, got)
		}
	}
	for _, banned := range []string{"Skipped", "hidden"} {
		if strings.Contains(got, banned) {
			t.Errorf("schema documents unencoded field %q", banned)
		}
	}
	// schemaInner sorts before schemaSample.
	if strings.Index(got, "schemaInner:") > strings.Index(got, "schemaSample:") {
		t.Error("components are not sorted by name")
	}
}

func TestSchemaComponentsRefuseUnknownTypes(t *testing.T) {
	type bad struct {
		C chan int `json:"c"`
	}
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(bad{})}}, nil)
	if err := writeSchemaComponents(&bytes.Buffer{}); err == nil {
		t.Fatal("want an error for a chan field")
	}
}

type schemaEmbedded struct {
	Extra string `json:"extra"`
}

type schemaWire struct {
	*schemaEmbedded
	ID      uuid.UUID       `json:"id"`
	MaybeID *uuid.UUID      `json:"maybe_id"`
	Raw     json.RawMessage `json:"raw"`
	Blob    []byte          `json:"blob"`
	Big     int64           `json:"big,string"`
	MaybeN  *int            `json:"maybe_n,string"`
	Flag    bool            `json:"flag,string,omitempty"`
	Name    string          `json:"name,string"`
}

// #2622: types that encode themselves, ",string" and embedded pointers
// are documented as encoding/json writes them.
func TestSchemaComponentsFollowEncodingJSON(t *testing.T) {
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaWire{})}}, nil)
	var buf bytes.Buffer
	if err := writeSchemaComponents(&buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{
		// extra comes from a nil-able embedded pointer, so it is optional.
		"      required:\n        - id\n        - maybe_id\n        - raw\n        - blob\n        - big\n        - maybe_n\n        - name\n      additionalProperties: false\n",
		"        extra:\n          type: string\n",
		"        id:\n          type: string\n          format: uuid\n",
		"        maybe_id:\n          oneOf:\n            - type: \"null\"\n            - type: string\n              format: uuid\n",
		"        raw:\n          {}\n",
		"        blob:\n          type: string\n          contentEncoding: base64\n",
		"        big:\n          type: string\n",
		"        maybe_n:\n          oneOf:\n            - type: \"null\"\n            - type: string\n",
		"        flag:\n          type: string\n",
		"        name:\n          type: string\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("schema missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "schemaEmbedded:") {
		t.Error("embedded pointer struct documented as its own component, not flattened")
	}
	if strings.Contains(got, "integer") {
		t.Errorf("a uuid or ,string field documented as an integer:\n%s", got)
	}

	// The wire agrees: encoding/json writes each of these as a string.
	n := 7
	enc, err := json.Marshal(schemaWire{
		schemaEmbedded: &schemaEmbedded{Extra: "e"},
		ID:             uuid.New(),
		Raw:            json.RawMessage(`{"a":1}`),
		Blob:           []byte("hi"),
		Big:            42,
		MaybeN:         &n,
		Flag:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(enc, &wire); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"extra", "id", "blob", "big", "maybe_n", "flag", "name"} {
		if _, ok := wire[k].(string); !ok {
			t.Errorf("encoding/json wrote %s as %T, the schema says string", k, wire[k])
		}
	}
	if _, ok := wire["raw"].(map[string]any); !ok {
		t.Errorf("encoding/json wrote raw as %T, want the embedded object", wire["raw"])
	}
}

func TestSchemaComponentsRefuseUnmappedMarshalers(t *testing.T) {
	type withPgtype struct {
		At pgtype.Timestamptz `json:"at"`
	}
	type withText struct {
		IP net.IP `json:"ip"`
	}
	type withPtr struct {
		S *pgtype.Text `json:"s"`
	}
	type inSlice struct {
		Xs []pgtype.UUID `json:"xs"`
	}
	for _, typ := range []reflect.Type{
		reflect.TypeOf(withPgtype{}), reflect.TypeOf(withText{}),
		reflect.TypeOf(withPtr{}), reflect.TypeOf(inSlice{}),
	} {
		withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: typ}}, nil)
		err := writeSchemaComponents(&bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "knownTypes") {
			t.Errorf("%s: want a knownTypes error, got %v", typ, err)
		}
	}
}

// #2716: a named number that encodes itself keeps its marshaler under
// ",string", so it is refused, not documented as a string.
type schemaCents int64

func (c schemaCents) MarshalJSON() ([]byte, error) { return []byte(`{"cents":1}`), nil }

func TestSchemaComponentsMarshalerBeatsQuoted(t *testing.T) {
	type quotedMarshaler struct {
		Price schemaCents `json:"price,string"`
	}
	enc, err := json.Marshal(quotedMarshaler{Price: 1})
	if err != nil {
		t.Fatal(err)
	}
	if string(enc) != `{"price":{"cents":1}}` {
		t.Fatalf("encoding/json wrote %s; the premise of this test no longer holds", enc)
	}
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(quotedMarshaler{})}}, nil)
	err = writeSchemaComponents(&bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "knownTypes") {
		t.Fatalf("want a knownTypes error, got %v", err)
	}
}

// #2716: the marshaler error names the schema and the field path.
func TestSchemaComponentsMarshalerErrorNamesThePath(t *testing.T) {
	type schemaLeaf struct {
		At pgtype.Timestamptz `json:"at"`
	}
	type schemaRoot struct {
		Items []schemaLeaf `json:"items"`
	}
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaRoot{})}}, nil)
	err := writeSchemaComponents(&bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "openapi: schemaRoot.items[].at: pgtype.Timestamptz implements") {
		t.Fatalf("want the path schemaRoot.items[].at in the error, got %v", err)
	}
}

type schemaDeep struct {
	Shadowed string `json:"shadowed"`
	Deep     string `json:"deep"`
}

type schemaMid struct {
	schemaDeep
	Shadowed int `json:"shadowed"`
}

type schemaTagA struct {
	Name string `json:"Name"`
}

type schemaTagB struct {
	Name int // untagged: loses to schemaTagA.Name at the same depth
}

type schemaSelf struct {
	// An embedding cycle: listed once, at the shallowest depth.
	*schemaSelf
	Loop string `json:"loop"`
}

var _ = schemaSelf{schemaSelf: nil}

// schemaConflict exercises encoding/json's dominance rules: the
// shallower field wins, a tagged field beats an untagged one at the same
// depth, and a tie drops both.
type schemaConflict struct {
	schemaMid
	schemaTagA
	schemaTagB
	schemaSelf
	Deep string `json:"deep_outer"`
	Top  bool   `json:"shadowed"`
}

// #2716: field-name conflicts resolve as encoding/json resolves them.
func TestJSONFieldsFollowEncodingJSONDominance(t *testing.T) {
	fields := jsonFields(reflect.TypeOf(schemaConflict{}))
	got := map[string]jsonField{}
	var names []string
	for _, f := range fields {
		if _, dup := got[f.Name]; dup {
			t.Errorf("JSON name %q listed twice", f.Name)
		}
		got[f.Name] = f
		names = append(names, f.Name)
	}

	enc, err := json.Marshal(schemaConflict{})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(enc, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire) != len(got) {
		t.Errorf("schema lists %v; encoding/json writes %s", names, enc)
	}
	for k := range wire {
		if _, ok := got[k]; !ok {
			t.Errorf("encoding/json writes %q, the schema omits it (%v)", k, names)
		}
	}
	if f := got["shadowed"]; f.Type != reflect.TypeOf(false) {
		t.Errorf("shadowed is %v, want the outer bool", f.Type)
	}
	if f := got["Name"]; f.Type != reflect.TypeOf("") || !f.tagged {
		t.Errorf("Name should come from the tagged schemaTagA.Name, got %+v", f)
	}
	if _, ok := wire["Name"].(string); !ok {
		t.Errorf("encoding/json wrote Name as %T, want string", wire["Name"])
	}
	if _, ok := wire["shadowed"].(bool); !ok {
		t.Errorf("encoding/json wrote shadowed as %T, want bool", wire["shadowed"])
	}
	// Declaration order survives the dominance pass.
	want := []string{"deep", "Name", "loop", "deep_outer", "shadowed"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("order %v, want %v", names, want)
	}
}

type SchemaTieA struct {
	Tie  string `json:"tie"`
	Keep string `json:"keep_a"`
}

type SchemaTieB struct {
	Tie  int    `json:"tie"`
	Keep string `json:"keep_b"`
}

type SchemaTwiceInner struct {
	Twice string `json:"twice"`
}

type SchemaTwiceL struct{ SchemaTwiceInner }

type SchemaTwiceR struct{ SchemaTwiceInner }

// #2716: a tie at one depth drops both fields, whether two structs tag
// one name or one struct is embedded twice. The type is built with
// reflect.StructOf because go vet (rightly) refuses the duplicate tag in
// a literal struct.
func TestJSONFieldsDropTies(t *testing.T) {
	typ := reflect.StructOf([]reflect.StructField{
		{Name: "SchemaTieA", Type: reflect.TypeOf(SchemaTieA{}), Anonymous: true},
		{Name: "SchemaTieB", Type: reflect.TypeOf(SchemaTieB{}), Anonymous: true},
		{Name: "SchemaTwiceL", Type: reflect.TypeOf(SchemaTwiceL{}), Anonymous: true},
		{Name: "SchemaTwiceR", Type: reflect.TypeOf(SchemaTwiceR{}), Anonymous: true},
	})
	var names []string
	for _, f := range jsonFields(typ) {
		names = append(names, f.Name)
	}
	enc, err := json.Marshal(reflect.New(typ).Elem().Interface())
	if err != nil {
		t.Fatal(err)
	}
	if string(enc) != `{"keep_a":"","keep_b":""}` {
		t.Fatalf("encoding/json wrote %s; the premise of this test no longer holds", enc)
	}
	if strings.Join(names, ",") != "keep_a,keep_b" {
		t.Errorf("schema lists %v; encoding/json writes %s", names, enc)
	}
}

func TestSchemaComponentsRefuseEnumOnNonString(t *testing.T) {
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf(schemaSample{})}},
		[]SchemaEnum{{Schema: "schemaSample", Field: "count", Values: []string{"1"}}})
	if err := writeSchemaComponents(&bytes.Buffer{}); err == nil {
		t.Fatal("want an error for an enum on an integer field")
	}
}

func TestSchemaComponentsRefuseNonStructResponse(t *testing.T) {
	withSchemas(t, []ResponseSchema{{Method: "GET", Path: "/x", Type: reflect.TypeOf([]string{})}}, nil)
	if err := writeSchemaComponents(&bytes.Buffer{}); err == nil {
		t.Fatal("want an error for a slice response type")
	}
}

// The remap review page reads these operations (#2394); each documents
// its 200 body with the reflected schema, not Ack.
func TestRemapOperationsDocumentReflectedSchemas(t *testing.T) {
	var buf bytes.Buffer
	if err := Generate(&buf, RouteSpecs); err != nil {
		t.Fatal(err)
	}
	spec := buf.String()
	for path, schema := range map[string]string{
		"/v1/controls/remap-proposals:\n    get:":                                "RemapProposalsResponse",
		"/v1/controls/remap-proposals/{id}/approve:\n    post:":                  "RemapDecision",
		"/v1/admin/crosswalk-edge-remap-proposals:\n    get:":                    "EdgeRemapProposalsResponse",
		"/v1/controls/remap-proposals/approve-unchanged:\n    post:":             "RemapBulkResult",
		"/v1/admin/crosswalk-edge-remap-proposals/approve-unchanged:\n    post:": "EdgeRemapBulkResult",
		"/v1/controls/remap-proposals/{id}/keep-legacy:\n    post:":              "RemapDecision",
		"/v1/controls/remap-proposals/{id}/reject:\n    post:":                   "RemapDecision",
	} {
		i := strings.Index(spec, "  "+path)
		if i < 0 {
			t.Fatalf("operation %q not in spec", path)
		}
		op := spec[i:]
		if j := strings.Index(op[len(path)+2:], "\n  /"); j >= 0 {
			op = op[:len(path)+2+j]
		}
		if !strings.Contains(op, `"200":`) || !strings.Contains(op, `$ref: "#/components/schemas/`+schema+`"`) {
			t.Errorf("%s does not document a 200 %s body:\n%s", path, schema, op)
		}
	}
	for _, want := range []string{
		"    RemapProposal:\n",
		"          enum:\n            - unchanged\n            - renamed\n            - split\n            - reused_id\n            - no_successor\n",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("spec missing %q", want)
		}
	}
}
