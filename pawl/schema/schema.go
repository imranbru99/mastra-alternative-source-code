// Package schema makes a small part of JSON Schema out of Go types, and checks
// JSON against it. Workflows use it for the input form and for questions, and
// agents use it to describe their tools.
//
// Fields are described with tags:
//
//	type Order struct {
//		Number string `json:"number" doc:"As printed on the invoice"`
//		Size   string `json:"size" enum:"small,large"`
//		Pieces int    `json:"pieces" min:"1" max:"500"`
//		Card   string `json:"card" pawl:"secret"`
//		Remark string `json:"remark,omitempty"`
//	}
//
// A field is required unless it is a pointer or has omitempty or omitzero.
package schema

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Schema describes a JSON value. An empty Type allows everything.
type Schema struct {
	Type        string // object, array, string, integer, number, boolean or empty
	Format      string // date-time or byte, for strings
	Description string
	Fields      []Field // of an object, in the order of the struct
	Items       *Schema // of an array, or the values of a map
	Enum        []string
	Min, Max    *float64
	Secret      bool // never leaves the program
}

// Field is a property of an object.
type Field struct {
	Name     string
	Required bool
	Schema   *Schema
}

const depth = 12

// Of returns the schema of T.
func Of[T any]() (*Schema, error) { return For(reflect.TypeFor[T]()) }

// For returns the schema of a type.
func For(t reflect.Type) (*Schema, error) { return build(t, 0) }

var (
	timeType = reflect.TypeFor[time.Time]()
	marshals = reflect.TypeFor[json.Marshaler]()
	texts    = reflect.TypeFor[encoding.TextMarshaler]()
)

func num(f float64) *float64 { return &f }

func build(t reflect.Type, d int) (*Schema, error) {
	if d > depth {
		return &Schema{}, nil // a type that contains itself
	}
	switch {
	case t.Kind() == reflect.Pointer:
		return build(t.Elem(), d)
	case t == timeType:
		return &Schema{Type: "string", Format: "date-time"}, nil
	case t.Implements(marshals) || reflect.PointerTo(t).Implements(marshals):
		return &Schema{}, nil
	case t.Implements(texts) || reflect.PointerTo(t).Implements(texts):
		return &Schema{Type: "string"}, nil
	}
	switch t.Kind() {
	case reflect.String:
		return &Schema{Type: "string"}, nil
	case reflect.Bool:
		return &Schema{Type: "boolean"}, nil
	case reflect.Float32, reflect.Float64:
		return &Schema{Type: "number"}, nil
	case reflect.Int, reflect.Int64:
		return &Schema{Type: "integer"}, nil
	case reflect.Int8, reflect.Int16, reflect.Int32:
		n := math.Pow(2, float64(t.Bits()-1))
		return &Schema{Type: "integer", Min: num(-n), Max: num(n - 1)}, nil
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		return &Schema{Type: "integer", Min: num(0)}, nil
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return &Schema{Type: "integer", Min: num(0), Max: num(math.Pow(2, float64(t.Bits())) - 1)}, nil
	case reflect.Interface:
		return &Schema{}, nil
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return &Schema{Type: "string", Format: "byte"}, nil
		}
		it, err := build(t.Elem(), d+1)
		return &Schema{Type: "array", Items: it}, err
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("schema: the keys of %v are not text", t)
		}
		it, err := build(t.Elem(), d+1)
		return &Schema{Type: "object", Items: it}, err
	case reflect.Struct:
		s := &Schema{Type: "object"}
		return s, s.add(t, d)
	}
	return nil, fmt.Errorf("schema: %v cannot be written as JSON", t)
}

func (s *Schema) add(t reflect.Type, d int) error {
	for f := range t.Fields() {
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct && ft != timeType {
			if err := s.add(ft, d+1); err != nil {
				return err
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		p, err := build(f.Type, d+1)
		if err != nil {
			return fmt.Errorf("%w (field %s)", err, f.Name)
		}
		p.Description, p.Secret = f.Tag.Get("doc"), f.Tag.Get("pawl") == "secret"
		if e := f.Tag.Get("enum"); e != "" {
			if p.Type != "string" {
				return fmt.Errorf("schema: enum is only for text (field %s)", f.Name)
			}
			p.Enum = strings.Split(e, ",")
		}
		for tag, to := range map[string]**float64{"min": &p.Min, "max": &p.Max} {
			if v := f.Tag.Get(tag); v != "" {
				n, err := strconv.ParseFloat(v, 64)
				if err != nil || p.Type != "integer" && p.Type != "number" {
					return fmt.Errorf("schema: %s:%q does not fit (field %s)", tag, v, f.Name)
				}
				*to = &n
			}
		}
		opt := f.Type.Kind() == reflect.Pointer || slices.ContainsFunc(strings.Split(opts, ","), func(o string) bool { return o == "omitempty" || o == "omitzero" })
		s.Fields = slices.DeleteFunc(s.Fields, func(x Field) bool { return x.Name == name })
		s.Fields = append(s.Fields, Field{Name: name, Required: !opt, Schema: p})
	}
	return nil
}

// Field returns a property by its name, or nil.
func (s *Schema) Field(name string) *Field {
	for i := range s.Fields {
		if s.Fields[i].Name == name {
			return &s.Fields[i]
		}
	}
	return nil
}

// MarshalJSON writes JSON Schema. Properties keep their order.
func (s *Schema) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	first := true
	put := func(k string, v any) {
		j, _ := json.Marshal(v)
		if !first {
			b.WriteByte(',')
		}
		first = false
		fmt.Fprintf(&b, "%q:%s", k, j)
	}
	b.WriteByte('{')
	if s.Type != "" {
		put("type", s.Type)
	}
	if s.Format != "" {
		put("format", s.Format)
	}
	if s.Description != "" {
		put("description", s.Description)
	}
	if len(s.Enum) > 0 {
		put("enum", s.Enum)
	}
	if s.Min != nil {
		put("minimum", *s.Min)
	}
	if s.Max != nil {
		put("maximum", *s.Max)
	}
	if s.Secret {
		put("x-secret", true)
	}
	if s.Type == "array" && s.Items != nil {
		put("items", s.Items)
	}
	if s.Type == "object" {
		if s.Items != nil {
			put("additionalProperties", s.Items)
		} else {
			var p bytes.Buffer
			req := []string{}
			for i, f := range s.Fields {
				if i > 0 {
					p.WriteByte(',')
				}
				k, _ := json.Marshal(f.Name)
				v, err := f.Schema.MarshalJSON()
				if err != nil {
					return nil, err
				}
				fmt.Fprintf(&p, "%s:%s", k, v)
				if f.Required {
					req = append(req, f.Name)
				}
			}
			put("properties", json.RawMessage("{"+p.String()+"}"))
			put("required", req)
			put("additionalProperties", false)
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON reads what MarshalJSON has written. It is safe for text from strangers.
func (s *Schema) UnmarshalJSON(b []byte) error { return s.read(b, 0) }

func (s *Schema) read(b []byte, d int) error {
	if d > depth+2 {
		return errors.New("schema: too deep")
	}
	var raw struct {
		Type, Format, Description string
		Enum                      []string
		Minimum, Maximum          *float64
		Secret                    bool `json:"x-secret"`
		Items                     json.RawMessage
		Properties                json.RawMessage
		Required                  []string
		Additional                json.RawMessage `json:"additionalProperties"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*s = Schema{Type: raw.Type, Format: raw.Format, Description: raw.Description, Enum: raw.Enum, Min: raw.Minimum, Max: raw.Maximum, Secret: raw.Secret}
	sub := func(b []byte) (*Schema, error) { x := &Schema{}; return x, x.read(b, d+1) }
	var err error
	if s.Type == "array" && len(raw.Items) > 0 {
		s.Items, err = sub(raw.Items)
		return err
	}
	if s.Type != "object" {
		return nil
	}
	if len(raw.Additional) > 0 && raw.Additional[0] == '{' {
		s.Items, err = sub(raw.Additional)
		return err
	}
	if len(raw.Properties) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw.Properties))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return errors.New("schema: properties are not an object")
	}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		p, err := sub(v)
		if err != nil {
			return err
		}
		name, _ := k.(string)
		s.Fields = append(s.Fields, Field{Name: name, Required: slices.Contains(raw.Required, name), Schema: p})
	}
	return nil
}

// Error says where a JSON value does not fit.
type Error struct{ Path, Text string }

func (e *Error) Error() string {
	if e.Path == "" {
		return e.Text
	}
	return e.Path + ": " + e.Text
}

// Check reports the first place where b does not fit.
func (s *Schema) Check(b []byte) error {
	if !utf8.Valid(b) {
		return &Error{"", "the text is not UTF-8"}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return &Error{"", "this is not valid JSON"}
	}
	if dec.More() {
		return &Error{"", "there is something after the JSON value"}
	}
	return s.check("", v)
}

func (s *Schema) check(path string, v any) error {
	bad := func(f string, a ...any) error { return &Error{path, fmt.Sprintf(f, a...)} }
	at := func(k string) string {
		if path == "" {
			return k
		}
		return path + "." + k
	}
	switch s.Type {
	case "string":
		t, ok := v.(string)
		if !ok {
			return bad("has to be text")
		}
		if len(s.Enum) > 0 && !slices.Contains(s.Enum, t) {
			return bad("has to be one of %s", strings.Join(s.Enum, ", "))
		}
		if s.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339, t); err != nil {
				return bad("has to be a time such as 2027-03-01T09:00:00Z")
			}
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return bad("has to be true or false")
		}
	case "integer", "number":
		n, ok := v.(json.Number)
		if !ok {
			return bad("has to be a number")
		}
		f, err := n.Float64()
		if err != nil {
			return bad("is out of range")
		}
		if s.Type == "integer" {
			_, e1 := strconv.ParseInt(n.String(), 10, 64)
			_, e2 := strconv.ParseUint(n.String(), 10, 64)
			if e1 != nil && (e2 != nil || s.Min == nil || *s.Min < 0) {
				return bad("has to be a whole number")
			}
		}
		if s.Min != nil && f < *s.Min {
			return bad("has to be at least %v", *s.Min)
		}
		if s.Max != nil && f > *s.Max {
			return bad("has to be at most %v", *s.Max)
		}
	case "array":
		l, ok := v.([]any)
		if !ok {
			return bad("has to be a list")
		}
		for i, x := range l {
			if s.Items != nil {
				if err := s.Items.check(fmt.Sprintf("%s[%d]", path, i), x); err != nil {
					return err
				}
			}
		}
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return bad("has to be an object")
		}
		if s.Items != nil {
			for k, x := range m {
				if err := s.Items.check(at(k), x); err != nil {
					return err
				}
			}
			return nil
		}
		for _, f := range s.Fields {
			x, there := m[f.Name]
			if !there || x == nil {
				if f.Required && f.Schema.Type != "" {
					return &Error{at(f.Name), "is missing"}
				}
				continue
			}
			if err := f.Schema.check(at(f.Name), x); err != nil {
				return err
			}
		}
		for k := range m {
			if s.Field(k) == nil {
				return &Error{at(k), "is not known here"}
			}
		}
	}
	return nil
}

// Secrets returns JSON pointers to the values in b that belong to secret fields.
func (s *Schema) Secrets(b []byte) []string {
	var v any
	if s == nil || json.Unmarshal(b, &v) != nil {
		return nil
	}
	out := []string{}
	s.secrets("", v, &out)
	slices.Sort(out)
	return out
}

func (s *Schema) secrets(path string, v any, out *[]string) {
	if v == nil {
		return
	}
	if s.Secret {
		*out = append(*out, path)
		return
	}
	switch x := v.(type) {
	case []any:
		if s.Items != nil {
			for i, e := range x {
				s.Items.secrets(path+"/"+strconv.Itoa(i), e, out)
			}
		}
	case map[string]any:
		for k, e := range x {
			p := path + "/" + Escape(k)
			if s.Items != nil {
				s.Items.secrets(p, e, out)
			} else if f := s.Field(k); f != nil {
				f.Schema.secrets(p, e, out)
			}
		}
	}
}

// Escape makes a name usable in a JSON pointer.
func Escape(k string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(k) }
