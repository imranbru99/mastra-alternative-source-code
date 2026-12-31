package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type base struct {
	ID int8 `json:"id"`
}

type tree struct {
	Kids []tree `json:"kids,omitempty"`
}

type all struct {
	base
	Name string         `json:"name" doc:"Who"`
	Size string         `json:"size" enum:"small,large"`
	N    int            `json:"n" min:"1" max:"10"`
	When time.Time      `json:"when"`
	Opt  *float64       `json:"opt"`
	List []string       `json:"list,omitempty"`
	Map  map[string]int `json:"map,omitempty"`
	Any  any            `json:"any"`
	Tree tree           `json:"tree,omitzero"`
	Card string         `json:"card,omitempty" pawl:"secret"`
	Skip string         `json:"-"`
	Deep []struct {
		Key string `json:"a/b" pawl:"secret"`
	} `json:"deep,omitempty"`
}

const good = `{"id":1,"name":"Ünal","size":"small","n":3,"when":"2027-01-01T00:00:00Z","any":null}`

func with(k, v string) string {
	var m map[string]json.RawMessage
	_ = json.Unmarshal([]byte(good), &m)
	m[k] = json.RawMessage(v)
	b, _ := json.Marshal(m)
	return string(b)
}

func TestCheck(t *testing.T) {
	s, err := Of[all]()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(s)
	var again Schema
	if err := json.Unmarshal(b, &again); err != nil {
		t.Fatal(err)
	}
	c, _ := json.Marshal(&again)
	if string(b) != string(c) || !strings.HasPrefix(string(b), `{"type":"object","properties":{"id":`) {
		t.Fatalf("\n%s\n%s", b, c)
	}
	for _, x := range []string{good, with("opt", "1.5"), with("opt", "null"), with("map", `{"a":1}`), with("tree", `{"kids":[{"kids":[]}]}`)} {
		if err := again.Check([]byte(x)); err != nil {
			t.Errorf("%s: %v", x, err)
		}
		var v all
		if err := json.Unmarshal([]byte(x), &v); err != nil {
			t.Errorf("Go cannot read what was checked: %v", err)
		}
	}
	for want, x := range map[string]string{
		"name: is missing": strings.Replace(good, `"name":"Ünal",`, "", 1), "name: has to be text": with("name", "1"), "size: has to be one of": with("size", `"huge"`),
		"n: has to be at most 10": with("n", "11"), "n: has to be a whole": with("n", "1.5"), "n: has to be a whole number": with("n", "1e1"), "id: has to be at most 127": with("id", "300"),
		"when: has to be a time": with("when", `"soon"`), "list[1]: has to be text": with("list", `["a",2]`), "map.a: has to be a number": with("map", `{"a":"b"}`),
		"NAME: is not known": with("NAME", `"x"`), "Skip: is not known": with("Skip", `"x"`), "valid JSON": "{", "after the": good + "{}", "an object": "[]", "not UTF-8": "\"\xff\"",
	} {
		if err := again.Check([]byte(x)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	x := with("card", `"4000"`)
	x = strings.TrimSuffix(x, "}") + `,"deep":[{"a/b":"k"}]}`
	if got := strings.Join(again.Secrets([]byte(x)), " "); got != "/card /deep/0/a~1b" {
		t.Error(got)
	}
}

func TestHostileSchemas(t *testing.T) {
	deep := strings.Repeat(`{"type":"array","items":`, 100) + "{}" + strings.Repeat("}", 100)
	for _, x := range []string{deep, `[]`, `{"type":"object","properties":[]}`, `{"type":5}`} {
		var s Schema
		if json.Unmarshal([]byte(x), &s) == nil {
			t.Errorf("%.60s was read", x)
		}
	}
}

func TestWrongTags(t *testing.T) {
	if _, err := Of[struct {
		A int `min:"x"`
	}](); err == nil {
		t.Error("min")
	}
	if _, err := Of[struct {
		A int `enum:"1,2"`
	}](); err == nil {
		t.Error("enum")
	}
	if _, err := Of[map[int]string](); err == nil {
		t.Error("map")
	}
	if _, err := Of[struct{ C chan int }](); err == nil {
		t.Error("chan")
	}
}
