// Package jsondoc reads and writes the JSON config sources of the repository (ADR 0066: a signed config payload is JSON in
// the Protobuf JSON mapping) with the order of their members kept, so that a tool can change one member structurally and
// write the rest back byte for byte. The one layout it writes is the layout of the committed sources: two spaces of
// indentation, `"key": value`, `{}` and `[]` when empty, no HTML escapes and a newline at the end. tools/configjson writes
// that layout, so a committed source read and written again is unchanged.
package jsondoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A Value is *Object, Array, string, json.Number, bool or nil (null).
type Value = any

// Array is a JSON array.
type Array = []Value

// Object is a JSON object whose members keep their order.
type Object struct {
	Members []Member
}

// Member is one member of an object.
type Member struct {
	Key   string
	Value Value
}

// Get returns the value of the member key.
func (o *Object) Get(key string) (Value, bool) {
	for _, m := range o.Members {
		if m.Key == key {
			return m.Value, true
		}
	}
	return nil, false
}

// Set replaces the value of the member key, or adds the member at the end.
func (o *Object) Set(key string, v Value) {
	for i := range o.Members {
		if o.Members[i].Key == key {
			o.Members[i].Value = v
			return
		}
	}
	o.Members = append(o.Members, Member{Key: key, Value: v})
}

// Parse reads one JSON value. A key twice in one object, and anything after the value, are refused: two readers could see
// two documents. Numbers keep their text.
func Parse(b []byte) (Value, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := parse(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("json: data after the value")
	}
	return v, nil
}

func parse(dec *json.Decoder) (Value, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("json: not JSON")
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil // string, json.Number, bool or nil
	}
	switch d {
	case '{':
		o := &Object{}
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, errors.New("json: not JSON")
			}
			k, _ := kt.(string)
			if seen[k] {
				return nil, errors.New("json: a key twice in one object")
			}
			seen[k] = true
			v, err := parse(dec)
			if err != nil {
				return nil, err
			}
			o.Members = append(o.Members, Member{Key: k, Value: v})
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("json: not JSON")
		}
		return o, nil
	case '[':
		a := Array{}
		for dec.More() {
			v, err := parse(dec)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, errors.New("json: not JSON")
		}
		return a, nil
	}
	return nil, fmt.Errorf("json: unexpected %v", d)
}

// Marshal writes a value in the layout of the committed sources, with a newline at the end.
func Marshal(v Value) []byte {
	var b strings.Builder
	write(&b, v, "")
	b.WriteString("\n")
	return []byte(b.String())
}

func write(b *strings.Builder, v Value, indent string) {
	inner := indent + "  "
	switch t := v.(type) {
	case *Object:
		if len(t.Members) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, m := range t.Members {
			b.WriteString(inner + Quote(m.Key) + ": ")
			write(b, m.Value, inner)
			if i < len(t.Members)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(indent + "}")
	case Array:
		if len(t) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, e := range t {
			b.WriteString(inner)
			write(b, e, inner)
			if i < len(t)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(indent + "]")
	case string:
		b.WriteString(Quote(t))
	case json.Number:
		b.WriteString(string(t))
	case bool:
		b.WriteString(strconv.FormatBool(t))
	case nil:
		b.WriteString("null")
	default:
		panic(fmt.Sprintf("jsondoc: not a JSON value: %T", v))
	}
}

// Quote writes a JSON string with encoding/json's escapes, but not its HTML escapes.
func Quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
