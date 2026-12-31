package pawl_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

var stops sync.Map

// work starts an engine that ends with the test.
func work(t testing.TB, j pawl.Journal, o pawl.Options, ws ...pawl.Definition) *pawl.Engine {
	t.Helper()
	if o.Poll == 0 {
		o.Poll = 5 * time.Millisecond
	}
	e := pawl.New(j, o)
	if err := e.Add(ws...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := e.Work(ctx); err != nil {
			t.Error(err)
		}
	}()
	f := sync.OnceFunc(func() { cancel(); <-done })
	stops.Store(e, f)
	t.Cleanup(f)
	return e
}

func stop(e *pawl.Engine) { f, _ := stops.Load(e); f.(func())() }

func later() time.Time { return time.Now().Add(time.Hour) }

func try[I, O any](t testing.TB, e *pawl.Engine, w pawl.Workflow[I, O], id string) (O, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := w.Wait(ctx, e, id)
	if errors.Is(err, context.DeadlineExceeded) {
		recs, _ := e.Records(context.Background(), id)
		for _, r := range recs {
			b, _ := json.Marshal(r)
			t.Log(string(b))
		}
		t.Fatal("the run does not end")
	}
	return out, err
}

func wait[I, O any](t testing.TB, e *pawl.Engine, w pawl.Workflow[I, O], id string) O {
	t.Helper()
	out, err := try(t, e, w, id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func start[I, O any](t testing.TB, e *pawl.Engine, w pawl.Workflow[I, O], in I, o ...pawl.StartOption) string {
	t.Helper()
	id, err := w.Start(t.Context(), e, in, o...)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func until(t testing.TB, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !f(); time.Sleep(3 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("this did not happen: " + what)
		}
	}
}

func pending(t testing.TB, e *pawl.Engine, id string) pawl.Pending {
	t.Helper()
	var p []pawl.Pending
	until(t, "the run needs somebody", func() bool { p, _ = e.Pending(context.Background(), id); return len(p) > 0 })
	return p[0]
}

func kinds(t testing.TB, e *pawl.Engine, id string, k pawl.Kind) (out []pawl.Record) {
	t.Helper()
	recs, err := e.Records(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Kind == k {
			out = append(out, r)
		}
	}
	return out
}

func add(n int) func(*pawl.Ctx, int) (int, error) {
	return func(_ *pawl.Ctx, x int) (int, error) { return x + n, nil }
}

func TestAllShapes(t *testing.T) {
	double := pawl.Step("double", func(_ *pawl.Ctx, n int) (int, error) { return n * 2, nil })
	first := pawl.Step("first", add(1))
	flow := first.
		Then(pawl.All("fan", double, pawl.Step("ten", add(10)))).
		Then(pawl.Each("each", 2, pawl.Step("plus", add(1)).Then(pawl.Step("again", add(1))))).
		Then(pawl.Step("sum", func(c *pawl.Ctx, l []int) (int, error) {
			f, err := first.Out(c)
			if err != nil {
				return 0, err
			}
			in, err := pawl.Input[int](c)
			return l[0]*1000 + l[1]*10 + f + in*0, err
		})).
		Then(pawl.Branch("size", func(n int) string {
			if n > 100 {
				return "large"
			}
			return "small"
		}, pawl.When("large", pawl.Step("mark", add(100000))), pawl.When("small", pawl.Step("mark", add(0))))).
		Then(pawl.Loop("up", 10, pawl.Step("more", add(1)), func(n int) bool { return n%10 != 0 })).
		Then(pawl.Both("both", pawl.Step("text", func(_ *pawl.Ctx, n int) (string, error) { return fmt.Sprint(n), nil }), pawl.Step("half", func(_ *pawl.Ctx, n int) (int, error) { return n / 2, nil }), func(a string, b int) string { return a + "/" + fmt.Sprint(b) })).
		Then(pawl.Sleep[string]("nap", 20*time.Millisecond))
	w := pawl.Define("shapes", 1, "everything", flow)
	for name, j := range map[string]pawl.Journal{"memory": pawl.Memory(), "sqlite": openSQL(t, t.TempDir()+"/j.db"), "file": openFile(t, t.TempDir()+"/j")} {
		t.Run(name, func(t *testing.T) {
			defer j.Close()
			e := work(t, j, pawl.Options{}, w)
			// 1+1=2 -> [4 12] -> [6 14] -> 6*1000+140+2 = 6142 -> 106142 -> 106150
			if got := wait(t, e, w, start(t, e, w, 1)); got != "106150/53075" {
				t.Fatal(got)
			}
			stop(e)
		})
	}
	if _, err := first.Out(nil2()); err == nil {
		t.Error("Out of another run")
	}
}

// nil2 is a context whose run has finished nothing.
func nil2() *pawl.Ctx {
	var c *pawl.Ctx
	j := pawl.Memory()
	w := pawl.Define("x", 1, "", pawl.Step("y", func(k *pawl.Ctx, n int) (int, error) { c = k; return n, nil }))
	e := pawl.New(j, pawl.Options{Poll: time.Millisecond})
	_ = e.Add(w)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = e.Work(ctx) }()
	id, _ := w.Start(ctx, e, 1)
	_, _ = w.Wait(ctx, e, id)
	cancel()
	return c
}

func TestMistakesInDefinitions(t *testing.T) {
	ok := pawl.Step("a", add(1))
	for want, w := range map[string]pawl.Definition{
		"there twice":        pawl.Define("w", 1, "", ok.Then(ok)),
		`"a/b" has a '/'`:    pawl.Define("w", 1, "", pawl.Step("a/b", add(1))),
		"versions begin":     pawl.Define("w", 0, "", ok),
		"Flow is empty":      pawl.Define("w", 1, "", ok.Then(pawl.Flow[int, int]{})),
		"types of Undo":      pawl.Define("w", 1, "", pawl.Step("a", add(1), pawl.Undo(func(*pawl.Ctx, string, int) error { return nil }))),
		"is nil":             pawl.Define("w", 1, "", pawl.Step[int, int]("a", nil)),
		"not a struct":       pawl.Define("w", 1, "", pawl.Ask[int, string]("a", nil)),
		"cannot be written":  pawl.Define("w", 1, "", pawl.Step("a", func(*pawl.Ctx, int) (func(), error) { return nil, nil })),
		"option Within":      pawl.Define("w", 1, "", ok.Otherwise(func(int) int { return 0 })),
		`the case "x" is th`: pawl.Define("w", 1, "", pawl.Branch("b", nil, pawl.When("x", ok), pawl.When("x", ok))),
	} {
		if err := pawl.New(pawl.Memory(), pawl.Options{}).Add(w); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	e := pawl.New(pawl.Memory(), pawl.Options{})
	w := pawl.Define("w", 1, "", ok)
	if e.Add(w) != nil || e.Add(w) == nil {
		t.Error("the same version was added twice")
	}
}

func TestRetries(t *testing.T) {
	var n atomic.Int32
	w := pawl.Define("retry", 1, "", pawl.Step("flaky", func(c *pawl.Ctx, _ int) (string, error) {
		if n.Add(1) < 3 {
			return "", errors.New("not yet")
		}
		return fmt.Sprint(c.Try(), c.Key()), nil
	}, pawl.Tries(3, 10*time.Millisecond)))
	e := work(t, pawl.Memory(), pawl.Options{}, w)
	id := start(t, e, w, 0)
	if out := wait(t, e, w, id); !strings.HasPrefix(out, "3") {
		t.Fatal(out)
	}
	f := kinds(t, e, id, pawl.StepFailed)
	if len(f) != 2 || f[0].Pause != 10*time.Millisecond || f[1].Pause != 20*time.Millisecond || f[0].Final {
		t.Fatalf("%+v", f)
	}
	n.Store(-100)
	id = start(t, e, w, 0)
	if _, err := try(t, e, w, id); !errors.Is(err, pawl.ErrFailed) || !strings.Contains(err.Error(), "flaky: not yet") {
		t.Fatal(err)
	}
	if n.Load() != -97 {
		t.Fatal("not three tries", n.Load())
	}
}

func TestErrorsThatEndARun(t *testing.T) {
	var n atomic.Int32
	for name, f := range map[string]func(*pawl.Ctx, int) (int, error){
		"permanent": func(*pawl.Ctx, int) (int, error) { return 0, fmt.Errorf("card: %w", pawl.Permanentf("refused")) },
		"panic":     func(*pawl.Ctx, int) (int, error) { var m map[string]int; m["a"] = 1; return 0, nil },
		"goexit":    func(*pawl.Ctx, int) (int, error) { runtime.Goexit(); return 0, nil },
	} {
		n.Store(0)
		w := pawl.Define("bad", 1, "", pawl.Step("a", func(c *pawl.Ctx, i int) (int, error) { n.Add(1); return f(c, i) }))
		e := work(t, pawl.Memory(), pawl.Options{Log: quiet()}, w)
		if _, err := try(t, e, w, start(t, e, w, 0)); !errors.Is(err, pawl.ErrFailed) || n.Load() != 1 {
			t.Errorf("%s: %v after %d calls", name, err, n.Load())
		}
	}
	// functions that are not steps can panic too
	boom := func(int) string { panic("boom") }
	w := pawl.Define("bad", 1, "", pawl.Branch("b", boom, pawl.When("x", pawl.Step("a", add(1)))))
	q := pawl.Define("ask", 1, "", pawl.Ask[int, struct{}]("q", func(int) pawl.Question { panic("boom") }))
	e := work(t, pawl.Memory(), pawl.Options{Log: quiet()}, w, q)
	if _, err := try(t, e, w, start(t, e, w, 0)); err == nil || !strings.Contains(err.Error(), "b: panic: boom") {
		t.Error(err)
	}
	if _, err := try(t, e, q, start(t, e, q, 0)); err == nil || !strings.Contains(err.Error(), "q: panic: boom") {
		t.Error(err)
	}
}

func TestUndo(t *testing.T) {
	var mu sync.Mutex
	did := []string{}
	do := func(s string) { mu.Lock(); did = append(did, s); mu.Unlock() }
	step := func(name string, fails int) pawl.Flow[int, int] {
		n := 0
		return pawl.Step(name, func(c *pawl.Ctx, i int) (int, error) { do(name); return i + 1, nil }, pawl.Undo(func(c *pawl.Ctx, in, out int) error {
			if n++; n <= fails {
				return errors.New("busy")
			}
			do(fmt.Sprintf("-%s %d>%d", name, in, out))
			return nil
		}), pawl.Tries(2, time.Millisecond))
	}
	end := pawl.Step("end", func(*pawl.Ctx, int) (int, error) { return 0, pawl.Permanentf("no") })
	w := pawl.Define("undo", 1, "", step("a", 1).Then(step("b", 5)).Then(step("c", 0)).Then(end))
	e := work(t, pawl.Memory(), pawl.Options{}, w)
	id := start(t, e, w, 0)
	_, err := try(t, e, w, id)
	if err == nil || !strings.Contains(err.Error(), "end: no (could not be undone: b)") {
		t.Fatal(err)
	}
	if got := strings.Join(did, ","); got != "a,b,c,-c 2>3,-a 0>1" {
		t.Fatal(got)
	}
	if n := len(kinds(t, e, id, pawl.UndoDone)); n != 2 {
		t.Fatal(n)
	}
}

type answer struct {
	Yes  bool   `json:"yes"`
	Note string `json:"note,omitempty"`
}

func TestAskAndEvent(t *testing.T) {
	ask := pawl.Ask[int, answer]("ok", func(n int) pawl.Question { return pawl.Question{Title: fmt.Sprint("Is ", n, " right?")} })
	paid := pawl.OnEvent[answer, int]("paid", "payment", func(a answer) string { return a.Note })
	w := pawl.Define("people", 1, "", ask.Then(paid))
	j := pawl.Memory()
	e := work(t, j, pawl.Options{}, w)
	id := start(t, e, w, 5)
	p := pending(t, e, id)
	if p.Question.Title != "Is 5 right?" || p.Path != "ok" || !strings.Contains(string(p.Question.Form), `"yes"`) {
		t.Fatalf("%+v", p)
	}
	for _, bad := range []any{1, map[string]any{"yes": "x"}, map[string]any{}, map[string]any{"yes": true, "more": 1}} {
		if e.Answer(t.Context(), id, "ok", bad, "me") == nil {
			t.Errorf("%v was taken", bad)
		}
	}
	if err := e.Answer(t.Context(), id, "paid", answer{}, "me"); !errors.Is(err, pawl.ErrNotWaiting) {
		t.Error(err)
	}
	// of many answers one counts
	var ok, taken atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			switch err := e.Answer(context.Background(), id, "ok", answer{Yes: true, Note: "k"}, fmt.Sprint(i)); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, pawl.ErrTaken):
				taken.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 || taken.Load() != 19 {
		t.Fatal(ok.Load(), taken.Load())
	}
	for i := range 3 { // the same message three times
		if fresh, err := e.Send(t.Context(), "m1", "payment", "k", 42); err != nil || fresh != (i == 0) {
			t.Fatal(fresh, err)
		}
	}
	if got := wait(t, e, w, id); got != 42 {
		t.Fatal(got)
	}
	// an event of the wrong form fails the step with a reason
	id = start(t, e, w, 6)
	pending(t, e, id)
	_ = e.Answer(t.Context(), id, "ok", answer{Note: "z"}, "me")
	_, _ = e.Send(t.Context(), "m2", "payment", "z", "forty")
	if _, err := try(t, e, w, id); err == nil || !strings.Contains(err.Error(), "right form") {
		t.Fatal(err)
	}
}

func TestNobodyAnswers(t *testing.T) {
	q := func(int) pawl.Question { return pawl.Question{Title: "?"} }
	hard := pawl.Define("hard", 1, "", pawl.Ask[int, answer]("q", q, pawl.Within(20*time.Millisecond)))
	soft := pawl.Define("soft", 1, "", pawl.Ask[int, answer]("q", q, pawl.Within(20*time.Millisecond)).Otherwise(func(n int) answer { return answer{Note: fmt.Sprint(n)} }).Then(pawl.Step("s", func(_ *pawl.Ctx, a answer) (string, error) { return a.Note, nil })))
	e := work(t, pawl.Memory(), pawl.Options{}, hard, soft)
	if _, err := try(t, e, hard, start(t, e, hard, 1)); err == nil || !strings.Contains(err.Error(), "nothing came in time") {
		t.Fatal(err)
	}
	if got := wait(t, e, soft, start(t, e, soft, 7)); got != "7" {
		t.Fatal(got)
	}
}

// A branch that sleeps wakes up although another one works, and one that waits does not hold a slot.
func TestBranchesDoNotHoldEachOther(t *testing.T) {
	var short atomic.Bool
	long := pawl.Step("long", func(c *pawl.Ctx, n int) (int, error) {
		for i := 0; i < 1000 && !short.Load(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if !short.Load() {
			return 0, pawl.Permanentf("the other branch never woke up")
		}
		return n, nil
	})
	nap := pawl.Sleep[int]("nap", 30*time.Millisecond).Then(pawl.Step("short", func(_ *pawl.Ctx, n int) (int, error) { short.Store(true); return n, nil }))
	w := pawl.Define("two", 1, "", pawl.All("all", long, nap))
	idle := pawl.Define("idle", 1, "", pawl.Sleep[int]("day", 24*time.Hour))
	e := work(t, pawl.Memory(), pawl.Options{AtOnce: 2}, w, idle)
	for range 20 {
		start(t, e, idle, 1)
	}
	if got := wait(t, e, w, start(t, e, w, 3)); !slices.Equal(got, []int{3, 3}) {
		t.Fatal(got)
	}
}

func TestStop(t *testing.T) {
	undone := make(chan bool, 1)
	began := make(chan bool, 9)
	first := pawl.Step("first", add(1), pawl.Undo(func(*pawl.Ctx, int, int) error { undone <- true; return nil }))
	slow := pawl.Step("slow", func(c *pawl.Ctx, n int) (int, error) { began <- true; <-c.Done(); return 0, context.Cause(c) })
	w := pawl.Define("stop", 1, "", first.Then(slow))
	idle := pawl.Define("idle", 1, "", pawl.Sleep[int]("day", 24*time.Hour))
	e := work(t, pawl.Memory(), pawl.Options{}, w, idle)
	id := start(t, e, w, 1)
	<-began
	if err := e.Stop(t.Context(), id, "wrong order", true, "Ada"); err != nil {
		t.Fatal(err)
	}
	if err := e.Stop(t.Context(), id, "again", false, "Bob"); err != nil && !errors.Is(err, pawl.ErrTaken) && !errors.Is(err, pawl.ErrEnded) {
		t.Fatal(err)
	}
	if _, err := try(t, e, w, id); !errors.Is(err, pawl.ErrStopped) || !strings.Contains(err.Error(), "wrong order") {
		t.Fatal(err)
	}
	<-undone
	if err := e.Stop(t.Context(), id, "late", false, ""); !errors.Is(err, pawl.ErrEnded) {
		t.Fatal(err)
	}
	id = start(t, e, idle, 1)
	until(t, "the run sleeps", func() bool { return len(kinds(t, e, id, pawl.WaitStarted)) == 1 })
	_ = e.Stop(t.Context(), id, "", false, "")
	if _, err := try(t, e, idle, id); !errors.Is(err, pawl.ErrStopped) {
		t.Fatal(err)
	}
}

func TestVersions(t *testing.T) {
	j := pawl.Memory()
	ask := pawl.Ask[int, answer]("ok", func(int) pawl.Question { return pawl.Question{} })
	end := func(s string) pawl.Flow[answer, string] {
		return pawl.Step("end", func(*pawl.Ctx, answer) (string, error) { return s, nil })
	}
	v1 := pawl.Define("v", 1, "", ask.Then(end("one")))
	e := work(t, j, pawl.Options{}, v1)
	id := start(t, e, v1, 1)
	pending(t, e, id)
	stop(e)
	// new code without a promise does not touch the run
	extra := pawl.Step("extra", func(_ *pawl.Ctx, a answer) (answer, error) { return a, nil })
	v2 := pawl.Define("v", 2, "", ask.Then(extra).Then(end("two")))
	e = work(t, j, pawl.Options{Log: quiet()}, v2)
	if os, _ := e.Orphans(t.Context()); len(os) != 1 || os[0].ID != id {
		t.Fatalf("%+v", os)
	}
	if err := e.Answer(t.Context(), id, "ok", answer{Yes: true}, ""); err == nil {
		t.Fatal("a run without code took an answer")
	}
	time.Sleep(30 * time.Millisecond)
	stop(e)
	// both versions side by side: each run stays with its own
	e = work(t, j, pawl.Options{}, v1, v2)
	id2 := start(t, e, v2, 1)
	pending(t, e, id2)
	for _, x := range []string{id, id2} {
		if err := e.Answer(t.Context(), x, "ok", answer{Yes: true}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := wait(t, e, v1, id), wait(t, e, v2, id2); a != "one" || b != "two" {
		t.Fatal(a, b)
	}
	id = start(t, e, v1, 1)
	pending(t, e, id)
	stop(e)
	// with the promise the new code finishes the old run
	c := v2.Continues(1)
	e = work(t, j, pawl.Options{}, c)
	if err := e.Answer(t.Context(), id, "ok", answer{Yes: true}, ""); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e, c, id); got != "two" {
		t.Fatal(got)
	}
	stop(e)
	// changed steps under the same version are noticed
	e = work(t, j, pawl.Options{}, v1)
	start(t, e, v1, 1, pawl.ID("same"))
	pending(t, e, "same")
	stop(e)
	e = work(t, j, pawl.Options{Log: quiet()}, pawl.Define("v", 1, "", ask.Then(extra).Then(end("x"))))
	if os, _ := e.Orphans(t.Context()); len(os) != 1 {
		t.Fatal("changed steps were not noticed")
	}
}

func TestOnceIsAskedAbout(t *testing.T) {
	var n atomic.Int32
	fail := errors.New("timeout")
	w := pawl.Define("once", 1, "", pawl.Step("pay", func(*pawl.Ctx, int) (string, error) {
		if n.Add(1) == 1 {
			return "", fail
		}
		return "paid", nil
	}, pawl.Once()))
	e := work(t, pawl.Memory(), pawl.Options{}, w)
	for _, c := range []struct {
		d     pawl.Decision
		out   string
		calls int32
		err   string
	}{{pawl.Again(), "paid", 2, ""}, {pawl.Use("by hand"), "by hand", 1, ""}, {pawl.GiveUp("no idea"), "", 1, "pay: no idea"}} {
		n.Store(0)
		id := start(t, e, w, 1)
		p := pending(t, e, id)
		if p.Unknown != "timeout" || p.Question != nil {
			t.Fatalf("%+v", p)
		}
		if err := e.Resolve(t.Context(), id, "pay", pawl.Use(7), ""); err == nil {
			t.Fatal("a result of the wrong type was taken")
		}
		if err := e.Resolve(t.Context(), id, "pay", c.d, "Ada"); err != nil {
			t.Fatal(err)
		}
		out, err := try(t, e, w, id)
		if out != c.out || n.Load() != c.calls || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q %v after %d calls", out, err, n.Load())
		}
	}
	// when it is certain that nothing has happened, nobody is asked
	n.Store(0)
	fail = pawl.NotDone(errors.New("connection refused"))
	w2 := pawl.Define("once2", 1, "", pawl.Step("pay", func(*pawl.Ctx, int) (string, error) {
		if n.Add(1) == 1 {
			return "", fail
		}
		return "paid", nil
	}, pawl.Once(), pawl.Tries(3, time.Millisecond)))
	_ = e.Add(w2)
	if got := wait(t, e, w2, start(t, e, w2, 1)); got != "paid" {
		t.Fatal(got)
	}
}

func TestCalls(t *testing.T) {
	var a, b atomic.Int32
	w := pawl.Define("calls", 1, "", pawl.Step("s", func(c *pawl.Ctx, _ int) (int, error) {
		x, err := pawl.Do(c, "a", func(k *pawl.Ctx) (int, error) { k.Spend(pawl.Usage{Micros: 5}); return int(a.Add(1)), nil })
		if err != nil {
			return 0, err
		}
		y, err := pawl.Do(c, "b", func(*pawl.Ctx) (int, error) {
			if b.Add(1) < 3 {
				return 0, errors.New("flaky")
			}
			return 10, nil
		})
		return x + y, err
	}, pawl.Tries(5, time.Millisecond)))
	twice := pawl.Define("twice", 1, "", pawl.Step("s", func(c *pawl.Ctx, _ int) (int, error) {
		f := func(*pawl.Ctx) (int, error) { return 1, nil }
		_, _ = pawl.Do(c, "a", f)
		return pawl.Do(c, "a", f)
	}))
	unsure := pawl.Define("unsure", 1, "", pawl.Step("s", func(c *pawl.Ctx, _ int) (string, error) {
		s, _ := pawl.Do(c, "a", func(*pawl.Ctx) (string, error) { a.Add(1); return "", errors.New("timeout") }, pawl.Once())
		return "ignored the error " + s, nil
	}))
	e := work(t, pawl.Memory(), pawl.Options{}, w, twice, unsure)
	id := start(t, e, w, 0)
	if got := wait(t, e, w, id); got != 11 || a.Load() != 1 || b.Load() != 3 {
		t.Fatal(got, a.Load(), b.Load())
	}
	if r := kinds(t, e, id, pawl.CallDone); len(r) != 2 || r[0].Used == nil || r[0].Used.Micros != 5 {
		t.Fatalf("%+v", r)
	}
	if _, err := try(t, e, twice, start(t, e, twice, 0)); err == nil || !strings.Contains(err.Error(), "made twice") {
		t.Fatal(err)
	}
	a.Store(0)
	id = start(t, e, unsure, 0)
	if p := pending(t, e, id); p.Call != "a" || p.Unknown != "timeout" {
		t.Fatalf("%+v", p)
	}
	if err := e.Resolve(t.Context(), id, "s", pawl.Use("known now"), ""); err != nil {
		t.Fatal(err)
	}
	if got := wait(t, e, unsure, id); got != "ignored the error known now" || a.Load() != 1 {
		t.Fatal(got, a.Load())
	}
}

func TestRepeat(t *testing.T) {
	var a, b atomic.Int32
	bad := atomic.Bool{}
	bad.Store(true)
	undone := atomic.Int32{}
	first := pawl.Step("a", func(*pawl.Ctx, int) (int, error) { return int(a.Add(1)), nil }, pawl.Undo(func(*pawl.Ctx, int, int) error { undone.Add(1); return nil }))
	w := pawl.Define("rep", 1, "", first.Then(pawl.Step("x", add(1))).Then(pawl.Step("b", func(_ *pawl.Ctx, n int) (int, error) {
		b.Add(1)
		if bad.Load() {
			return 0, pawl.Permanentf("bad day")
		}
		return n * 100, nil
	})))
	e := work(t, pawl.Memory(), pawl.Options{}, w)
	id := start(t, e, w, 1)
	_, _ = try(t, e, w, id)
	if undone.Load() != 1 {
		t.Fatal("not undone")
	}
	if _, err := e.Repeat(t.Context(), id, "nowhere"); err == nil {
		t.Fatal("repeated from a step that does not exist")
	}
	r2, err := e.Repeat(t.Context(), id, "b")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = try(t, e, w, r2)
	if undone.Load() != 1 || a.Load() != 1 || b.Load() != 2 {
		t.Fatal("what was taken over was done or undone again", undone.Load(), a.Load(), b.Load())
	}
	bad.Store(false)
	r3, _ := e.Repeat(t.Context(), id, "b", pawl.ID("third"), pawl.By("Ada"))
	if got := wait(t, e, w, r3); got != 200 || a.Load() != 1 {
		t.Fatal(got)
	}
	r4, _ := e.Repeat(t.Context(), id, "")
	if got := wait(t, e, w, r4); got != 300 || a.Load() != 2 {
		t.Fatal(got)
	}
	if r, _ := e.Get(t.Context(), r4); r.From != id {
		t.Fatal(r)
	}
}

func TestLimits(t *testing.T) {
	big := pawl.Define("big", 1, "", pawl.Step("a", func(_ *pawl.Ctx, n int) (string, error) { return strings.Repeat("x", n), nil }))
	round := pawl.Define("round", 1, "", pawl.Loop("l", 3, pawl.Step("a", add(1)), func(int) bool { return true }))
	late := pawl.Define("late", 1, "", pawl.Step("a", func(c *pawl.Ctx, n int) (int, error) { <-c.Done(); return 0, c.Err() }, pawl.Timeout(10*time.Millisecond), pawl.Tries(2, time.Millisecond)))
	e := work(t, pawl.Memory(), pawl.Options{MaxValue: 1000}, big, round, late)
	wait(t, e, big, start(t, e, big, 900))
	if _, err := try(t, e, big, start(t, e, big, 2000)); err == nil || !strings.Contains(err.Error(), "the limit is 1000") {
		t.Fatal(err)
	}
	if _, err := try(t, e, round, start(t, e, round, 0)); err == nil || !strings.Contains(err.Error(), "3 rounds") {
		t.Fatal(err)
	}
	id := start(t, e, late, 0)
	if _, err := try(t, e, late, id); err == nil || !strings.Contains(err.Error(), "deadline") || len(kinds(t, e, id, pawl.StepStarted)) != 2 {
		t.Fatal(err)
	}
	if _, err := e.StartJSON(t.Context(), "big", []byte(`"text"`)); err == nil {
		t.Fatal("an input of the wrong type was taken")
	}
	if _, err := e.StartJSON(t.Context(), "big", []byte(`5`), pawl.ID("a\nb")); err == nil {
		t.Fatal("a strange ID was taken")
	}
}

type order struct {
	Name string            `json:"name"`
	Card string            `json:"card" pawl:"secret"`
	Keys map[string]string `json:"keys,omitempty" pawl:"secret"`
}

func TestSecrets(t *testing.T) {
	const card = "4000-1234-5678"
	w := pawl.Define("sec", 1, "",
		pawl.Step("a", func(c *pawl.Ctx, o order) (map[string]any, error) {
			c.Note("charging %s", o.Card)
			return map[string]any{"url": "https://pay.example/?c=" + o.Card, "fine": "yes", "m": map[string]int{o.Card: 1}}, nil
		}).Then(pawl.Step("p", func(*pawl.Ctx, map[string]any) (string, error) { return "private text", nil }, pawl.Private())).
			Then(pawl.Step("b", func(c *pawl.Ctx, _ string) (int, error) {
				o, _ := pawl.Input[order](c)
				if o.Card != card {
					return 0, errors.New("the program itself has lost the secret")
				}
				return 0, pawl.Permanentf("card %s was refused", o.Card)
			})))
	e := work(t, pawl.Memory(), pawl.Options{}, w)
	id := start(t, e, w, order{Name: "Ada", Card: card, Keys: map[string]string{"hush-hush": "quiet1"}})
	_, err := try(t, e, w, id)
	if err == nil || strings.Contains(err.Error(), card) {
		t.Fatal(err)
	}
	recs, _ := e.Records(t.Context(), id)
	all := ""
	for _, r := range recs {
		r.Data = r.Shown()
		b, _ := json.Marshal(r)
		all += string(b) + "\n"
	}
	for _, s := range []string{card, "hush-hush", "quiet1", "private text"} {
		if strings.Contains(all, s) {
			t.Errorf("%q leaves the program:\n%s", s, all)
		}
	}
	if !strings.Contains(all, `"fine":"yes"`) || !strings.Contains(all, `"name":"Ada"`) || !strings.Contains(all, "card [secret] was refused") {
		t.Error("too much was removed:\n" + all)
	}
}

type clock struct {
	mu  sync.Mutex
	off time.Duration
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return time.Now().Add(c.off) }
func (c *clock) move(d time.Duration) {
	c.mu.Lock()
	c.off += d
	c.mu.Unlock()
}

func TestClockChanges(t *testing.T) {
	for name, j := range map[string]pawl.Journal{"memory": pawl.Memory(), "sqlite": openSQL(t, t.TempDir()+"/j.db")} {
		t.Run(name, func(t *testing.T) {
			defer j.Close()
			c := &clock{}
			day := pawl.Define("day", 1, "", pawl.Sleep[int]("d", 24*time.Hour))
			nap := pawl.Define("nap", 1, "", pawl.Sleep[int]("n", 3*time.Second))
			e := work(t, j, pawl.Options{Now: c.now}, day, nap)
			a := start(t, e, day, 1)
			until(t, "a sleeps", func() bool { return len(kinds(t, e, a, pawl.WaitStarted)) == 1 })
			c.move(25 * time.Hour)
			wait(t, e, day, a)
			b := start(t, e, nap, 1)
			until(t, "b sleeps", func() bool { return len(kinds(t, e, b, pawl.WaitStarted)) == 1 })
			c.move(-72 * time.Hour) // a pause of three seconds must not become three days
			wait(t, e, nap, b)
			if w := kinds(t, e, b, pawl.WaitStarted); len(w) != 2 || w[1].Text == "" {
				t.Fatalf("%+v", w)
			}
			stop(e)
		})
	}
}

func TestClockSetBackWhileOthersWork(t *testing.T) {
	c := &clock{}
	free := make(chan bool)
	long := pawl.Step("long", func(k *pawl.Ctx, n int) (int, error) {
		select {
		case <-free:
		case <-k.Done():
		}
		return n, k.Err()
	})
	after := pawl.Sleep[int]("n", time.Second).Then(pawl.Step("open", func(_ *pawl.Ctx, n int) (int, error) { close(free); return n, nil }))
	w := pawl.Define("two", 1, "", pawl.All("both", long, after))
	e := work(t, pawl.Memory(), pawl.Options{Now: c.now}, w)
	id := start(t, e, w, 1)
	until(t, "it sleeps", func() bool { return len(kinds(t, e, id, pawl.WaitStarted)) == 1 })
	c.move(-72 * time.Hour)
	wait(t, e, w, id)
}

// The clock is set back by three days after each of its first readings in turn,
// so also between the moment in which a run works out when it goes on and the
// moment in which that is written down.
func TestClockSetBackAtAnyReading(t *testing.T) {
	for _, kind := range []string{"memory", "sqlite"} {
		for n := range int64(16) {
			t.Run(fmt.Sprint(kind, n), func(t *testing.T) {
				t.Parallel()
				j := pawl.Memory()
				if kind == "sqlite" {
					j = openSQL(t, t.TempDir()+"/j.db")
				}
				defer j.Close()
				var readings atomic.Int64
				now := func() time.Time {
					if readings.Add(1) > n {
						return time.Now().Add(-72 * time.Hour)
					}
					return time.Now()
				}
				nap := pawl.Define("nap", 1, "", pawl.Sleep[int]("n", time.Second))
				e := work(t, j, pawl.Options{Now: now, Poll: time.Hour}, nap)
				id := start(t, e, nap, 1)
				go func() { // the loop looks at the journal only when something is started
					for t.Context().Err() == nil {
						time.Sleep(300 * time.Millisecond)
						_, _ = nap.Start(t.Context(), e, 1, pawl.ID("other"))
					}
				}()
				wait(t, e, nap, id)
				stop(e)
			})
		}
	}
}

func TestClosing(t *testing.T) {
	j := pawl.Memory()
	var n atomic.Int32
	began := make(chan bool, 5)
	w := pawl.Define("close", 1, "", pawl.Step("a", func(c *pawl.Ctx, _ int) (int, error) {
		if n.Add(1) == 1 {
			began <- true
			<-c.Done()
			return 0, context.Cause(c)
		}
		return c.Try(), nil
	}, pawl.Tries(1, 0)))
	e := work(t, j, pawl.Options{Grace: 20 * time.Millisecond}, w)
	id := start(t, e, w, 0)
	<-began
	stop(e)
	e = work(t, j, pawl.Options{}, w)
	if got := wait(t, e, w, id); got != 1 {
		t.Fatal("a closed program counts as a failure of the step: try", got)
	}
}
