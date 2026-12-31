package model_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

func serve(t *testing.T, f http.HandlerFunc) *model.Client {
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return &model.Client{Base: s.URL + "/v1/", Key: "k-secret", Name: "m", PriceIn: 2_000_000, PriceOut: 8_000_000}
}

func hi(t *testing.T, m model.Model, emit func(string)) (model.Answer, error) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	return m.Ask(ctx, model.Request{Messages: []model.Message{{Role: "user", Text: "hi"}}, Emit: emit})
}

func TestAnswer(t *testing.T) {
	type args struct {
		A string `json:"a" pawl:"secret"`
	}
	sch, _ := schema.Of[args]()
	var got map[string]any
	m := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k-secret" {
			t.Error(r.URL, r.Header)
		}
		_, _ = io.WriteString(w, `{"model":"m-1","choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"t","arguments":"{\"a\":\"b\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":3}}`)
	})
	a, err := m.Ask(t.Context(), model.Request{MaxOut: 5, Tools: []model.Tool{{Name: "t", About: "x", Args: sch}}, Messages: []model.Message{
		{Role: "user", Text: "hi"}, {Role: "assistant", Calls: []model.Call{{ID: "c0", Tool: "t", Args: "{}"}}}, {Role: "tool", For: "c0", Text: "r"}}})
	if err != nil || len(a.Message.Calls) != 1 || a.Message.Calls[0] != (model.Call{ID: "c1", Tool: "t", Args: `{"a":"b"}`}) {
		t.Fatal(a, err)
	}
	if a.Used != (pawl.Usage{Model: "m-1", In: 10, Out: 3, Micros: 44, Requests: 1}) {
		t.Errorf("%+v", a.Used)
	}
	b, _ := json.Marshal(got)
	for _, w := range []string{`"content":null`, `"tool_call_id":"c0"`, `"max_tokens":5`, `"parameters":{`, `"required":["a"]`} {
		if !strings.Contains(string(b), w) {
			t.Errorf("%s is missing in %s", w, b)
		}
	}
}

func TestStream(t *testing.T) {
	m := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, s := range []string{`{"choices":[{"delta":{"content":"He"}}]}`, `{"choices":[{"delta":{"content":"llo"}}]}`, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"t","arguments":"{\"x\""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]},"finish_reason":"tool_calls"}]}`, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2}}`, `[DONE]`} {
			fmt.Fprintf(w, "data: %s\n\n", s)
		}
	})
	got := ""
	a, err := hi(t, m, func(s string) { got += s + "," })
	if err != nil || got != "He,llo," || a.Message.Text != "Hello" || a.Message.Calls[0].Args != `{"x":1}` || a.Used.Out != 2 {
		t.Fatal(got, a, err)
	}
}

func TestErrorsAreClassed(t *testing.T) {
	status := func(n int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(n)
			_, _ = io.WriteString(w, "k-secret is wrong")
		}
	}
	stream := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"He\"}}]}\n\n")
	}
	for name, c := range map[string]struct {
		f    http.HandlerFunc
		want string
	}{
		"429": {status(429), "not done"}, "503": {status(503), "not done"}, "401": {status(401), "permanent"}, "400": {status(400), "permanent"}, "307": {status(307), "permanent"},
		"502": {status(502), "unknown"}, "broken": {func(w http.ResponseWriter, _ *http.Request) { panic(http.ErrAbortHandler) }, "unknown"},
		"slow":   {func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }, "unknown"},
		"nohtml": {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }, "unknown"},
		"empty":  {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"choices":[]}`) }, "unknown"},
		"cut":    {stream, "unknown"},
	} {
		_, err := hi(t, serve(t, c.f), func(string) {})
		got := "unknown"
		if pawl.IsNotDone(err) {
			got = "not done"
		} else if pawl.IsPermanent(err) {
			got = "permanent"
		}
		if err == nil || got != c.want || strings.Contains(err.Error(), "k-secret") || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%s: %v is %s, want %s", name, err, got, c.want)
		}
	}
	if _, err := hi(t, &model.Client{Base: "http://127.0.0.1:1/v1"}, nil); !pawl.IsNotDone(err) {
		t.Error("a refused connection", err)
	}
	if _, err := hi(t, model.NewScript(), nil); err == nil {
		t.Error("an empty script answers")
	}
}
