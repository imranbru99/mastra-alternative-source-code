package pawl_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// These tests start this test program again as a child and kill it for good at
// every point of a run. The child writes each effect to a file, as a service
// outside of the program would see it.

type effects struct{ path string }

func (f effects) add(key, name string) {
	w, err := os.OpenFile(f.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	defer w.Close()
	if _, err := fmt.Fprintf(w, "%d %s %s\n", os.Getpid(), key, name); err != nil {
		panic(err)
	}
}

type effect struct{ pid, key, name string }

func (f effects) read(t *testing.T) (out []effect) {
	b, err := os.Open(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for s := bufio.NewScanner(b); s.Scan(); {
		p := strings.SplitN(s.Text(), " ", 3)
		out = append(out, effect{p[0], p[1], p[2]})
	}
	return out
}

func crashFlow(f effects) (pawl.Workflow[int, int], pawl.Workflow[int, int]) {
	step := func(name string, d int, o ...pawl.Option) pawl.Flow[int, int] {
		return pawl.Step(name, func(c *pawl.Ctx, n int) (int, error) { f.add(c.Key(), c.Path()); return n + d, nil }, append(o, pawl.Tries(9, time.Millisecond))...)
	}
	sum := pawl.Step("sum", func(_ *pawl.Ctx, l []int) (int, error) { return l[0] + l[1], nil })
	calls := pawl.Step("calls", func(c *pawl.Ctx, n int) (int, error) {
		a, err := pawl.Do(c, "one", func(k *pawl.Ctx) (int, error) { f.add(k.Key(), "calls one"); return n + 1, nil })
		if err != nil {
			return 0, err
		}
		return pawl.Do(c, "two", func(k *pawl.Ctx) (int, error) { f.add(k.Key(), "ONCE two"); return a + 1, nil }, pawl.Once())
	})
	pay := pawl.Step("pay", func(c *pawl.Ctx, n int) (int, error) { f.add(c.Key(), "ONCE pay"); return n + 1, nil }, pawl.Once())
	good := pawl.Define("good", 1, "", step("a", 1).
		Then(pawl.All("both", step("b", 1), step("c", 2))).Then(sum).
		Then(pawl.OnEvent[int, int]("paid", "payment", func(int) string { return "k" })).
		Then(pawl.Loop("round", 5, step("r", 1), func(n int) bool { return n < 102 })).
		Then(pay).Then(calls).
		Then(pawl.Sleep[int]("nap", 5*time.Millisecond)).
		Then(step("last", 1)))
	undo := func(name string) pawl.Option {
		return pawl.Undo(func(c *pawl.Ctx, _, _ int) error { f.add(c.Key(), "undo "+name); return nil })
	}
	bad := pawl.Define("bad", 1, "", step("x", 1, undo("x")).Then(step("y", 1, undo("y"))).
		Then(pawl.Step("z", func(*pawl.Ctx, int) (int, error) { return 0, pawl.Permanentf("no") })))
	return good, bad
}

func openKind(kind, dir string) (pawl.Journal, error) {
	if kind == "file" {
		return pawl.File(filepath.Join(dir, "j"))
	}
	return sqlOpen(filepath.Join(dir, "j"))
}

// TestChild is the child. It does nothing in a normal test run.
func TestChild(t *testing.T) {
	dir := os.Getenv("PAWL_CHILD")
	if dir == "" {
		t.Skip("only for the other tests")
	}
	at, nth, _ := strings.Cut(os.Getenv("PAWL_KILL"), ":")
	kill, _ := strconv.Atoi(nth)
	j, err := openKind(os.Getenv("PAWL_KIND"), dir)
	if err != nil {
		t.Fatal(err)
	}
	f := effects{filepath.Join(dir, "effects")}
	good, bad := crashFlow(f)
	e := pawl.New(j, pawl.Options{Poll: 2 * time.Millisecond, Silent: 2 * time.Second})
	var n atomic.Int32
	e.Watch(func(point string) {
		if (at == "any" || at == point) && int(n.Add(1)) == kill {
			p, _ := os.FindProcess(os.Getpid())
			_ = p.Kill()
			select {}
		}
	})
	if err := e.Add(good, bad); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- e.Work(ctx) }()
	for _, w := range []pawl.Workflow[int, int]{good, bad} {
		if _, err := w.Start(ctx, e, 0, pawl.ID(w.Name())); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if _, err := e.Send(ctx, fmt.Sprint("m", i), "payment", "k", 100+i); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		// a person looks into the books of the bank and says what has happened
		ps, _ := e.Pending(ctx, "good")
		for _, p := range ps {
			name, val := "ONCE pay", 103
			if p.Call == "two" {
				name, val = "ONCE two", 105
			}
			d := pawl.Again()
			if slices.ContainsFunc(f.read(t), func(x effect) bool { return x.name == name }) {
				d = pawl.Use(val)
			}
			if err := e.Resolve(ctx, "good", p.Path, d, "Ada"); err != nil && !errors.Is(err, pawl.ErrTaken) && !errors.Is(err, pawl.ErrNotWaiting) {
				t.Fatal(err)
			}
		}
		a, _ := e.Get(ctx, "good")
		b, _ := e.Get(ctx, "bad")
		if a.Status != pawl.Open && b.Status != pawl.Open {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the runs do not end")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
}

func child(t *testing.T, kind, dir string, kill string) (killed bool) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1")
	c.Env = append(os.Environ(), "PAWL_CHILD="+dir, "PAWL_KIND="+kind, "PAWL_KILL="+kill)
	out, err := c.CombinedOutput()
	if err == nil {
		return false
	}
	if x, ok := errors.AsType[*exec.ExitError](err); ok && x.ExitCode() == -1 {
		return true
	}
	t.Fatalf("the child has failed: %v\n%s", err, out)
	return false
}

// finished returns the keys of steps that the journal calls done.
func look(t *testing.T, kind, dir string) (recs []pawl.Record) {
	j, err := openKind(kind, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if recs, err = j.Since(t.Context(), 0, 100000); err != nil {
		t.Fatal(err)
	}
	return recs
}

func checkRuns(t *testing.T, kind, dir string, crashes int) {
	t.Helper()
	recs := look(t, kind, dir)
	events, done := map[string]int{}, map[string]int{}
	for i, r := range recs {
		if r.Seq != int64(i+1) {
			t.Fatalf("record %d has the number %d", i+1, r.Seq)
		}
		if r.Kind == pawl.WaitOver && r.Ref != "" {
			events[r.Ref]++
		}
		if r.Kind == pawl.StepDone || r.Kind == pawl.UndoDone || r.Kind == pawl.CallDone {
			done[r.Run+" "+string(r.Kind)+" "+r.Path+" "+r.Do]++
		}
		if r.Kind == pawl.RunDone && string(r.Data) != "106" {
			t.Errorf("the result is %s", r.Data)
		}
		if r.Kind == pawl.RunDone && r.Run != "good" || r.Kind == pawl.RunFailed && r.Run != "bad" || r.Kind == pawl.StepFailed && r.Path != "z" {
			t.Errorf("%+v", r)
		}
	}
	for k, n := range done {
		if n != 1 {
			t.Errorf("%s is finished %d times", k, n)
		}
	}
	if len(events) != 1 || events["m0"] != 1 {
		t.Errorf("events: %v", events)
	}
	count, twice := map[string]int{}, 0
	for _, x := range (effects{filepath.Join(dir, "effects")}).read(t) {
		if count[x.key]++; count[x.key] > 1 {
			twice++
			if strings.HasPrefix(x.name, "ONCE") {
				t.Errorf("%s happened twice", x.name)
			}
		}
	}
	// a, b, c, two rounds, pay, one, two, last, x, y and two times undo
	if len(count) != 13 {
		t.Errorf("%d different effects, want 13: %v", len(count), count)
	}
	// two runs and two branches: at most three steps can be under way when the program is killed
	if twice > crashes*3 {
		t.Errorf("%d effects were repeated after %d crashes", twice, crashes)
	}
}

func TestKilledAtEveryPoint(t *testing.T) {
	points := []string{"before step", "step started", "step returned", "step recorded", "call started", "call returned", "wait started", "event taken", "undo started", "undo returned"}
	for _, kind := range []string{"sqlite", "file"} {
		for _, point := range points {
			t.Run(kind+" "+point, func(t *testing.T) {
				t.Parallel()
				for n := 1; ; n++ {
					dir := t.TempDir()
					if !child(t, kind, dir, fmt.Sprint(point, ":", n)) {
						if n == 1 {
							t.Fatal("never killed here")
						}
						checkRuns(t, kind, dir, 0)
						break
					}
					before := look(t, kind, dir)
					old := effects{filepath.Join(dir, "effects")}.read(t)
					if child(t, kind, dir, "") {
						t.Fatal("killed without a reason")
					}
					checkRuns(t, kind, dir, 1)
					// what was finished before the end of the first program was not touched by the second
					paths := map[string]bool{}
					for _, r := range before {
						if r.Kind == pawl.StepDone {
							paths[r.Path] = true
						}
					}
					for _, x := range (effects{filepath.Join(dir, "effects")}).read(t)[len(old):] {
						if paths[x.name] {
							t.Errorf("killed at %d: the finished step %s was repeated", n, x.name)
						}
					}
					after := look(t, kind, dir)
					for i := range before {
						if a, b := js(before[i]), js(after[i]); a != b {
							t.Fatalf("an old record has changed:\n%s\n%s", a, b)
						}
					}
				}
			})
		}
	}
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// Killed again and again, a run still comes to its end.
func TestKilledManyTimes(t *testing.T) {
	dir, n := t.TempDir(), 0
	for child(t, "sqlite", dir, "any:9") {
		if n++; n > 40 {
			t.Fatal("no progress")
		}
	}
	t.Log(n, "times killed")
	checkRuns(t, "sqlite", dir, n)
}

// Killed from outside at any moment, also in the middle of writing.
func TestKilledAtAnyMoment(t *testing.T) {
	for _, kind := range []string{"sqlite", "file"} {
		dir, n := t.TempDir(), 0
		for i := range 25 {
			c := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1")
			c.Env = append(os.Environ(), "PAWL_CHILD="+dir, "PAWL_KIND="+kind, "PAWL_KILL=")
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Duration(8+i*3) * time.Millisecond)
			_ = c.Process.Kill()
			if c.Wait() != nil {
				n++
			}
		}
		child(t, kind, dir, "")
		t.Log(kind, n, "times killed")
		checkRuns(t, kind, dir, n)
	}
}

// A step that ends the program each time is given up after a while.
func TestStepThatKillsTheProgram(t *testing.T) {
	if dir := os.Getenv("PAWL_POISON"); dir != "" {
		j, _ := openKind("sqlite", dir)
		w := pawl.Define("poison", 1, "", pawl.Step("p", func(*pawl.Ctx, int) (int, error) { os.Exit(9); return 0, nil }))
		e := work(t, j, pawl.Options{}, w)
		_, err := try(t, e, w, start(t, e, w, 1, pawl.ID("p")))
		if err == nil || !strings.Contains(err.Error(), "ended 5 times") {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	for i := 1; ; i++ {
		c := exec.Command(os.Args[0], "-test.run=^TestStepThatKillsTheProgram$")
		c.Env = append(os.Environ(), "PAWL_POISON="+dir)
		if out, err := c.CombinedOutput(); err == nil {
			if i != 6 {
				t.Fatalf("given up at start %d\n%s", i, out)
			}
			return
		}
		if i > 8 {
			t.Fatal("never given up")
		}
	}
}

// Two processes work on one journal. One is killed, the other one takes over at once.
func TestTwoProcesses(t *testing.T) {
	if dir := os.Getenv("PAWL_PAIR"); dir != "" {
		j, err := openKind("sqlite", dir)
		if err != nil {
			t.Fatal(err)
		}
		pair(t, j, dir, os.Getenv("PAWL_SLOW") != "")
		select {}
	}
	dir := t.TempDir()
	j := openSQL(t, filepath.Join(dir, "j"))
	defer j.Close()
	spawn := func(slow string) *exec.Cmd {
		c := exec.Command(os.Args[0], "-test.run=^TestTwoProcesses$")
		c.Env = append(os.Environ(), "PAWL_PAIR="+dir, "PAWL_SLOW="+slow)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	a := spawn("yes")
	defer func() { _ = a.Process.Kill(); _ = a.Wait() }()
	w := pairFlow(dir, false)
	e := pawl.New(j, pawl.Options{})
	_ = e.Add(w)
	ids := []string{}
	for range 30 {
		ids = append(ids, start(t, e, w, 1))
	}
	f := effects{filepath.Join(dir, "effects")}
	until(t, "the first process is in the middle of steps", func() bool { return len(f.read(t)) >= 5 })
	_ = a.Process.Kill()
	_ = a.Wait()
	b, c := spawn(""), spawn("")
	defer func() { _ = b.Process.Kill(); _ = b.Wait(); _ = c.Process.Kill(); _ = c.Wait() }()
	began := time.Now()
	// more work until both have done something, however slowly this machine starts them
	until(t, "both processes work", func() bool {
		seen := map[string]bool{}
		for _, x := range f.read(t) {
			seen[x.pid] = true
		}
		if len(seen) < 3 {
			ids = append(ids, start(t, e, w, 1))
		}
		return len(seen) == 3
	})
	for _, id := range ids {
		if got := wait(t, e, w, id); got != 4 {
			t.Fatal(got)
		}
	}
	if d := time.Since(began); d > 25*time.Second {
		t.Errorf("it took %v, so the runs of the dead process were not taken over at once", d)
	}
	pids, count := map[string]bool{}, map[string]int{}
	for _, x := range f.read(t) {
		pids[x.pid] = true
		count[x.key]++
	}
	again := 0
	for _, n := range count {
		again += n - 1
	}
	if len(count) != 3*len(ids) || again > 16 || len(pids) != 3 {
		t.Errorf("%d effects, %d repeated, %d processes", len(count), again, len(pids))
	}
	for _, id := range ids {
		if n := len(kinds(t, e, id, pawl.StepDone)); n != 3 {
			t.Errorf("%d finished steps", n)
		}
	}
}

func pairFlow(dir string, slow bool) pawl.Workflow[int, int] {
	f := effects{filepath.Join(dir, "effects")}
	step := func(name string) pawl.Flow[int, int] {
		return pawl.Step(name, func(c *pawl.Ctx, n int) (int, error) {
			f.add(c.Key(), name)
			if slow {
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(10 * time.Millisecond)
			return n + 1, nil
		})
	}
	return pawl.Define("pair", 1, "", step("a").Then(step("b")).Then(step("c")))
}

func pair(t *testing.T, j pawl.Journal, dir string, slow bool) {
	e := pawl.New(j, pawl.Options{Poll: 5 * time.Millisecond, Silent: time.Minute})
	if err := e.Add(pairFlow(dir, slow)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = e.Work(context.Background()) }()
}
