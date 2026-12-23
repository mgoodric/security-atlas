package oscal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// unmarshalStrict is json.Unmarshal for a signed file: every object key
// must be one v declares, spelled exactly, and appear once. encoding/json
// matches keys case-insensitively and keeps the last, so without this a
// file could verify while another tool reads a different value from it.
// json.RawMessage values are not looked into: their bytes are what is
// signed.
func unmarshalStrict(raw []byte, v any) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return err
	}
	return checkKeys(json.NewDecoder(bytes.NewReader(raw)), reflect.TypeOf(v))
}

// checkKeys consumes the next value from dec, which decodes into t.
func checkKeys(dec *json.Decoder, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	isList := t.Kind() == reflect.Slice && t != reflect.TypeFor[json.RawMessage]()
	if t.Kind() != reflect.Struct && !isList {
		var skip json.RawMessage
		return dec.Decode(&skip)
	}
	open, err := dec.Token()
	if err != nil || open == nil { // nil: a JSON null
		return err
	}
	var fields map[string]reflect.Type
	if !isList {
		fields = jsonFields(t)
	}
	seen := map[string]bool{}
	for dec.More() {
		var next reflect.Type
		if isList {
			next = t.Elem()
		} else {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := tok.(string)
			if next = fields[key]; next == nil {
				return fmt.Errorf("unknown key %q", key)
			}
			if seen[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true
		}
		if err := checkKeys(dec, next); err != nil {
			return err
		}
	}
	_, err = dec.Token() // the closing delimiter
	return err
}

// jsonFields maps each JSON key of struct t to its field type. A field of
// t replaces a same-named one of an embedded struct, as in encoding/json.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	var own []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.Anonymous {
			own = append(own, f)
			continue
		}
		for key, ft := range jsonFields(f.Type) {
			fields[key] = ft
		}
	}
	for _, f := range own {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		fields[name] = f.Type
	}
	return fields
}
