package agent_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/agent"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
)

type look struct {
	City string `json:"city" doc:"The name of the city"`
	Days int    `json:"days,omitempty" min:"1" max:"7"`
}

func engine(t *testing.T, j pawl.Journal, w pawl.Definition) (*pawl.Engine, func()) {
	t.Helper()
	e := pawl.New(j, pawl.Options{Poll: 2 * time.Millisecond, Grace: 30 * time.Millisecond})
	if err := e.Add(w); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { _ = e.Work(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return e, stop
}

func flow(a agent.Agent) pawl.Workflow[string, string] {
	return pawl.Define("talk", 1, "", pawl.Step("answer", func(c *pawl.Ctx, q string) (string, error) {
		r, err := a.Run(c, "a", "room", q)
		return r.Text, err
	}, pawl.Tries(4, time.Millisecond)))
}

func get(t *testing.T, e *pawl.Engine, w pawl.Workflow[string, string], id string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return w.Wait(ctx, e, id)
}

func TestToolsAndRestart(t *testing.T) {
	var used atomic.Int32
	weather := agent.NewTool("weather", "Looks up the weather", func(_ *pawl.Ctx, l look) (map[string]any, error) {
		used.Add(1)
		if l.City == "Atlantis" {
			return nil, errors.New("this city is not known")
		}
		return map[string]any{"city": l.City, "degrees": 7}, nil
	})
	s := model.NewScript(
		[]model.Call{{Tool: "weather", Args: `{"city":"Oslo"}`}, {Tool: "weather", Args: `{"town":"Oslo"}`}, {Tool: "nothing", Args: ``}},
		pawl.NotDone(errors.New("busy")),
		model.Call{Tool: "weather", Args: `{"city":"Atlantis"}`},
		"Seven degrees.")
	streamed := ""
	w := flow(agent.Agent{Model: s, Task: "Be short.", Tools: []agent.Tool{weather}, Emit: func(_, t string) { streamed += t }})
	e, _ := engine(t, pawl.Memory(), w)
	id, _ := w.Start(t.Context(), e, "How warm is it?")
	out, err := get(t, e, w, id)
	if err != nil || out != "Seven degrees." || streamed != out || used.Load() != 2 {
		t.Fatal(out, err, streamed, used.Load())
	}
	asked := s.Asked()
	if len(asked) != 4 { // the refused request is sent again, the first one is not
		t.Fatal(len(asked))
	}
	all := ""
	for _, m := range asked[3].Messages {
		all += m.Role + ":" + m.Text + "|"
	}
	for _, want := range []string{"system:Be short.|user:How warm is it?|", `tool:{"city":"Oslo","degrees":7}|`, "The arguments do not fit: city: is missing", "There is no tool", "did not work: this city is not known"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q is missing in %s", want, all)
		}
	}
}

func TestLimitsAndMemory(t *testing.T) {
	tool := agent.NewTool("x", "", func(*pawl.Ctx, struct{}) (string, error) { return "ok", nil })
	many := []any{}
	for range 5 {
		many = append(many, model.Call{Tool: "x"})
	}
	w := flow(agent.Agent{Model: model.NewScript(many...), Tools: []agent.Tool{tool}, Rounds: 3})
	e, _ := engine(t, pawl.Memory(), w)
	id, _ := w.Start(t.Context(), e, "go")
	if _, err := get(t, e, w, id); err == nil || !strings.Contains(err.Error(), "no result after 3 requests") {
		t.Fatal(err)
	}
	dear := func(model.Request) (model.Answer, error) {
		return model.Answer{Message: model.Message{Calls: []model.Call{{ID: "1", Tool: "x"}}}, Used: pawl.Usage{Micros: 600, Requests: 1}}, nil
	}
	s := model.NewScript(dear, dear, dear)
	w = flow(agent.Agent{Model: s, Tools: []agent.Tool{tool}, MaxMicros: 1000})
	e, _ = engine(t, pawl.Memory(), w)
	id, _ = w.Start(t.Context(), e, "go")
	if _, err := get(t, e, w, id); err == nil || !strings.Contains(err.Error(), "have cost 1200") || len(s.Asked()) != 2 {
		t.Fatal(err)
	}
	s = model.NewScript("Hello Ada.", "You are Ada.")
	w = flow(agent.Agent{Model: s, Memory: agent.NewMemory()})
	e, _ = engine(t, pawl.Memory(), w)
	for i, q := range []string{"I am Ada.", "Who am I?"} {
		id, _ = w.Start(t.Context(), e, q)
		if _, err := get(t, e, w, id); err != nil {
			t.Fatal(i, err)
		}
	}
	if got := fmt.Sprint(s.Asked()[1].Messages); !strings.Contains(got, "I am Ada.") || !strings.Contains(got, "Hello Ada.") || strings.Count(got, "Who am I?") != 1 {
		t.Fatal(got)
	}
	bad := agent.NewTool("bad name", "", func(*pawl.Ctx, int) (string, error) { return "", nil })
	w = flow(agent.Agent{Model: s, Tools: []agent.Tool{bad}})
	e, _ = engine(t, pawl.Memory(), w)
	id, _ = w.Start(t.Context(), e, "go")
	if _, err := get(t, e, w, id); err == nil {
		t.Fatal("a tool without a proper name was taken")
	}
}

// The program closes, or the run is stopped, while a request is out.
func TestRequestIsOut(t *testing.T) {
	for _, how := range []string{"close", "stop"} {
		out := make(chan bool, 5)
		s := model.NewScript(func(model.Request) (model.Answer, error) {
			out <- true
			time.Sleep(60 * time.Millisecond)
			return model.Answer{}, errors.New("the connection to the model broke off")
		}, "second")
		w := flow(agent.Agent{Model: s})
		j := pawl.Memory()
		e, stop := engine(t, j, w)
		id, _ := w.Start(t.Context(), e, "go")
		<-out
		if how == "stop" {
			_ = e.Stop(t.Context(), id, "enough", false, "")
			if _, err := get(t, e, w, id); !errors.Is(err, pawl.ErrStopped) {
				t.Fatal(err)
			}
			recs, _ := e.Records(t.Context(), id)
			n := 0
			for _, r := range recs {
				if r.Kind == pawl.CallUnknown {
					n++
				}
			}
			if n != 1 || len(s.Asked()) != 1 {
				t.Fatal("the unknown outcome is not in the journal", n)
			}
			continue
		}
		stop()
		e, _ = engine(t, j, w)
		time.Sleep(50 * time.Millisecond)
		p, _ := e.Pending(t.Context(), id)
		if len(p) != 1 || p[0].Call != "a model 1" || len(s.Asked()) != 1 {
			t.Fatalf("%+v %d", p, len(s.Asked()))
		}
		if err := e.Resolve(t.Context(), id, "answer", pawl.Again(), "Ada"); err != nil {
			t.Fatal(err)
		}
		if got, err := get(t, e, w, id); got != "second" || len(s.Asked()) != 2 {
			t.Fatal(got, err)
		}
	}
}
