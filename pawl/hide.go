package pawl

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

// Hidden is what stands in place of a value that must not leave the program.
const Hidden = "[secret]"

// shortest secret that is also looked for inside of other texts. Shorter ones would hide half of a run.
const shortest = 6

// secretsIn collects the texts and numbers at the given pointers.
func secretsIn(data []byte, at []string, into map[string]bool) {
	if len(at) == 0 {
		return
	}
	v, err := decode(data)
	if err != nil {
		return
	}
	var add func(p string, v any, in bool)
	keep := func(t string) {
		if len(t) >= shortest && t != Hidden {
			into[t] = true
		}
	}
	add = func(p string, v any, in bool) {
		in = in || slices.Contains(at, p)
		switch x := v.(type) {
		case []any:
			for i, e := range x {
				add(p+"/"+strconv.Itoa(i), e, in)
			}
		case map[string]any:
			for k, e := range x {
				add(p+"/"+schema.Escape(k), e, in)
			}
		default:
			if in {
				keep(leafText(v))
			}
		}
	}
	add("", v, false)
}

func leafText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

// hide returns pointers to everything in data that is secret by its type or contains a known secret.
func hide(s *schema.Schema, all bool, data []byte, known map[string]bool) []string {
	if len(data) == 0 {
		return nil
	}
	if all {
		return []string{""}
	}
	at := s.Secrets(data)
	if len(known) == 0 {
		return at
	}
	v, err := decode(data)
	if err != nil {
		return []string{""}
	}
	var look func(p string, v any)
	look = func(p string, v any) {
		if slices.Contains(at, p) {
			return
		}
		switch x := v.(type) {
		case []any:
			for i, e := range x {
				look(p+"/"+strconv.Itoa(i), e)
			}
		case map[string]any:
			for k := range x {
				if holds(k, known) {
					at = append(at, p) // a secret name: the whole object goes
					return
				}
			}
			for k, e := range x {
				look(p+"/"+schema.Escape(k), e)
			}
		default:
			if holds(leafText(v), known) {
				at = append(at, p)
			}
		}
	}
	look("", v)
	slices.Sort(at)
	return at
}

func holds(t string, known map[string]bool) bool {
	for k := range known {
		if strings.Contains(t, k) {
			return true
		}
	}
	return false
}

// mask takes known secrets out of a text.
func mask(t string, known map[string]bool) string {
	ks := []string{}
	for k := range known {
		if strings.Contains(t, k) {
			ks = append(ks, k)
		}
	}
	slices.SortFunc(ks, func(a, b string) int { return len(b) - len(a) })
	for _, k := range ks {
		t = strings.ReplaceAll(t, k, Hidden)
	}
	return t
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	return v, d.Decode(&v)
}

// blank replaces everything at the given pointers.
func blank(p string, v any, at []string) any {
	if slices.Contains(at, p) {
		return Hidden
	}
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = blank(p+"/"+strconv.Itoa(i), x[i], at)
		}
	case map[string]any:
		for k := range x {
			x[k] = blank(p+"/"+schema.Escape(k), x[k], at)
		}
	}
	return v
}

// Shown returns the data of a record as it may leave the program: every hidden value is replaced.
func (r Record) Shown() json.RawMessage {
	if len(r.Hide) == 0 || len(r.Data) == 0 {
		return r.Data
	}
	gone, _ := json.Marshal(Hidden)
	if slices.Contains(r.Hide, "") {
		return gone
	}
	v, err := decode(r.Data)
	if err != nil {
		return gone
	}
	out, err := json.Marshal(blank("", v, r.Hide))
	if err != nil {
		return gone
	}
	return out
}
