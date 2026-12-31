package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

// input is one field of a form that was made from a schema.
type input struct {
	Name, Label, Help, Type string // text, long, number, bool, choice, time, list, json, secret or group
	Options                 []string
	Required                bool
	Min, Max                string
	Kids                    []input
}

// inputs makes a form. Names begin with "in", so they cannot meet other fields.
func inputs(s *schema.Schema, at string, depth int) []input {
	if s == nil || s.Type != "object" || s.Items != nil {
		return []input{{Name: at, Label: "Input as JSON", Type: "json", Required: true}}
	}
	out := []input{}
	for i, f := range s.Fields {
		if i == 60 {
			break
		}
		x := input{Name: at + "." + f.Name, Label: short(f.Name, 60), Help: short(f.Schema.Description, 300), Required: f.Required}
		num := func(p *float64) string {
			if p == nil {
				return ""
			}
			return strconv.FormatFloat(*p, 'f', -1, 64)
		}
		switch t := f.Schema; {
		case t.Secret && t.Type == "string":
			x.Type = "secret"
		case t.Type == "string" && len(t.Enum) > 0:
			x.Type, x.Options = "choice", t.Enum
		case t.Type == "string" && t.Format == "date-time":
			x.Type = "time"
		case t.Type == "string" && (strings.Contains(strings.ToLower(f.Name), "text") || strings.Contains(strings.ToLower(f.Name), "note") || strings.Contains(strings.ToLower(f.Name), "message")):
			x.Type = "long"
		case t.Type == "string":
			x.Type = "text"
		case t.Type == "integer", t.Type == "number":
			x.Type, x.Min, x.Max = "number", num(t.Min), num(t.Max)
			if x.Options = []string{"any"}; t.Type == "integer" {
				x.Options = []string{"1"}
			}
		case t.Type == "boolean":
			x.Type = "bool"
		case t.Type == "array" && t.Items != nil && t.Items.Type == "string" && len(t.Items.Enum) == 0:
			x.Type = "list"
		case t.Type == "object" && t.Items == nil && depth < 3 && f.Required:
			x.Type, x.Kids = "group", inputs(t, x.Name, depth+1)
		default:
			x.Type = "json"
		}
		out = append(out, x)
	}
	return out
}

// fill reads the fields of a form into JSON that fits the schema.
func fill(s *schema.Schema, at string, f url.Values, depth int) (any, error) {
	raw := func(name, label string) (json.RawMessage, error) {
		t := strings.TrimSpace(f.Get(name))
		if t == "" {
			return nil, nil
		}
		if !json.Valid([]byte(t)) {
			return nil, userErr("%s: this is not valid JSON.", label)
		}
		return json.RawMessage(t), nil
	}
	if s == nil || s.Type != "object" || s.Items != nil {
		b, err := raw(at, "Input")
		if err == nil && b == nil {
			err = userErr("Enter the input as JSON.")
		}
		return b, err
	}
	out := map[string]any{}
	for _, x := range inputs(s, at, depth) {
		key := strings.TrimPrefix(x.Name, at+".")
		v := f.Get(x.Name)
		switch x.Type {
		case "bool":
			if v != "" || x.Required {
				out[key] = v != ""
			}
			continue
		case "group":
			k, err := fill(s.Field(key).Schema, x.Name, f, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = k
			continue
		case "list":
			l := []string{}
			for _, line := range strings.Split(v, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					l = append(l, line)
				}
			}
			if len(l) > 0 || x.Required {
				out[key] = l
			}
			continue
		}
		if x.Type != "secret" && x.Type != "long" {
			v = strings.TrimSpace(v)
		}
		if v == "" {
			if x.Required {
				return nil, userErr("Fill in “%s”.", x.Label)
			}
			continue
		}
		switch x.Type {
		case "number":
			if _, err := strconv.ParseFloat(v, 64); err != nil || !json.Valid([]byte(v)) {
				return nil, userErr("“%s” has to be a number.", x.Label)
			}
			out[key] = json.Number(v)
		case "time":
			t, err := time.Parse("2006-01-02T15:04", v)
			if err != nil {
				if t, err = time.Parse(time.RFC3339, v); err != nil {
					return nil, userErr("“%s” has to be a date with a time.", x.Label)
				}
			}
			out[key] = t.UTC().Format(time.RFC3339)
		case "json":
			b, err := raw(x.Name, "“"+x.Label+"”")
			if err != nil {
				return nil, err
			}
			out[key] = b
		case "long":
			out[key] = strings.ReplaceAll(v, "\r\n", "\n")
		default:
			out[key] = v
		}
	}
	return out, nil
}

// typed reads a whole form and checks it.
func typed(s *schema.Schema, f url.Values) (json.RawMessage, error) {
	v, err := fill(s, "in", f, 0)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, checked(s, b)
}

func checked(s *schema.Schema, b json.RawMessage) error {
	if len(b) > 500_000 {
		return userErr("The input is longer than 500 kB. Keep large things in files and hand on their names.")
	}
	if s != nil {
		if err := s.Check(b); err != nil {
			return userErr("The input does not fit: %v.", err)
		}
	}
	return nil
}

func schemaOf(s string) *schema.Schema {
	x := &schema.Schema{}
	if s == "" || json.Unmarshal([]byte(s), x) != nil {
		return nil
	}
	return x
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
