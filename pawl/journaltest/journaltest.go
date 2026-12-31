// Package journaltest checks a pawl.Journal. Call Run from a test of your own
// journal:
//
//	func TestJournal(t *testing.T) {
//		journaltest.Run(t, func(t *testing.T) pawl.Journal { return open(t.TempDir()) })
//	}
package journaltest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

var bg = context.Background()

// Run tests a journal. open returns a new and empty one each time.
func Run(t *testing.T, open func(t *testing.T) pawl.Journal) {
	for name, f := range map[string]func(*testing.T, pawl.Journal){
		"create once": createOnce, "order": order, "lease": lease, "take over": takeOver, "rest": rests, "poke": poke, "once": once,
		"events": events, "event before the wait": eventFirst, "prune": prune, "one winner": oneWinner, "clock set back": clockBack, "large": large,
	} {
		t.Run(name, func(t *testing.T) {
			j := open(t)
			defer j.Close()
			f(t, j)
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func is(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got the error %v, want %v", err, want)
	}
}

var now = time.Date(2027, 3, 1, 9, 0, 0, 0, time.UTC)

func add(t *testing.T, j pawl.Journal, id string) {
	t.Helper()
	_, fresh, err := j.Create(bg, pawl.Run{ID: id, Workflow: "w", Version: 1, Shape: "s", Status: pawl.Open, Created: now}, []pawl.Record{{Kind: pawl.RunStarted, At: now, Data: json.RawMessage(`{"a":1}`)}})
	must(t, err)
	if !fresh {
		t.Fatalf("%s is not new", id)
	}
}

func worker(id string, at time.Time) pawl.Worker {
	return pawl.Worker{ID: id, Now: at, Codes: []pawl.Code{{Workflow: "w", Version: 1, Shape: "s"}}, Silent: time.Minute}
}

func claim(t *testing.T, j pawl.Journal, id string, at time.Time) pawl.Lease {
	t.Helper()
	l, ok, err := j.Claim(bg, worker(id, at))
	must(t, err)
	if !ok {
		t.Fatal("there is no work")
	}
	return l
}

func none(t *testing.T, j pawl.Journal, at time.Time) {
	t.Helper()
	if l, ok, err := j.Claim(bg, worker("other", at)); ok || err != nil {
		t.Fatalf("got work %v or an error %v", l, err)
	}
}

func createOnce(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	r, fresh, err := j.Create(bg, pawl.Run{ID: "a", Workflow: "other", Status: pawl.Open}, []pawl.Record{{Kind: pawl.RunStarted}})
	must(t, err)
	if fresh || r.Workflow != "w" {
		t.Fatal("the run was replaced")
	}
	recs, err := j.Records(bg, "a", 0)
	must(t, err)
	if len(recs) != 1 || string(recs[0].Data) != `{"a":1}` || !recs[0].At.Equal(now) {
		t.Fatalf("%+v", recs)
	}
	_, err = j.Get(bg, "b")
	is(t, err, pawl.ErrNoRun)
	_, err = j.Records(bg, "b", 0)
	is(t, err, pawl.ErrNoRun)
	is(t, j.Post(bg, "b", pawl.Record{Kind: pawl.Note}), pawl.ErrNoRun)
	if j.ID() == "" {
		t.Fatal("the journal has no ID")
	}
}

func order(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	add(t, j, "b")
	l := claim(t, j, "me", now)
	must(t, j.Append(bg, l, pawl.Record{Kind: pawl.Note, Text: "1"}, pawl.Record{Kind: pawl.Note, Text: "2"}))
	all, err := j.Since(bg, 0, 100)
	must(t, err)
	for i, r := range all {
		if r.Seq != int64(i+1) {
			t.Fatalf("there is a gap: %+v", all)
		}
	}
	if len(all) != 4 || all[2].N != 2 || all[3].N != 3 || all[3].Run != l.Run.ID {
		t.Fatalf("%+v", all)
	}
	part, err := j.Since(bg, 2, 1)
	must(t, err)
	if len(part) != 1 || part[0].Text != "1" {
		t.Fatalf("%+v", part)
	}
	rs, err := j.List(bg, pawl.Filter{})
	must(t, err)
	if len(rs) != 2 || rs[0].ID != "b" {
		t.Fatalf("%+v", rs)
	}
}

func lease(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	if _, ok, _ := j.Claim(bg, pawl.Worker{ID: "x", Now: now, Codes: []pawl.Code{{Workflow: "w", Version: 2}}, Silent: time.Minute}); ok {
		t.Fatal("a worker without the code got the run")
	}
	if _, ok, _ := j.Claim(bg, pawl.Worker{ID: "x", Now: now, Codes: []pawl.Code{{Workflow: "w", Version: 1, Shape: "changed"}}, Silent: time.Minute}); ok {
		t.Fatal("a worker with other steps got the run")
	}
	l := claim(t, j, "me", now)
	none(t, j, now)
	_, err := j.Renew(bg, l)
	must(t, err)
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Until: now, Pokes: l.Pokes}))
	is(t, j.Append(bg, l, pawl.Record{Kind: pawl.Note}), pawl.ErrLeaseLost)
	is(t, j.Release(bg, l, pawl.Rest{}), pawl.ErrLeaseLost)
	_, err = j.Renew(bg, l)
	is(t, err, pawl.ErrLeaseLost)
	l = claim(t, j, "me", now)
	must(t, j.Append(bg, l, pawl.Record{Kind: pawl.RunDone, At: now, Data: json.RawMessage("1")}))
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Until: now, Pokes: l.Pokes}))
	none(t, j, now.Add(time.Hour))
	r, err := j.Get(bg, "a")
	must(t, err)
	if r.Status != pawl.Done || !r.Ended.Equal(now) {
		t.Fatalf("%+v", r)
	}
	is(t, j.Post(bg, "a", pawl.Record{Kind: pawl.Note}), pawl.ErrEnded)
}

func takeOver(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	old := claim(t, j, "old", now)
	w := worker("new", now.Add(100*time.Hour)) // the clock of the wall alone must not end a lease
	w.Silent = 300 * time.Millisecond
	if _, ok, _ := j.Claim(bg, w); ok {
		t.Fatal("the run was taken away at once")
	}
	var l pawl.Lease
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		var ok bool
		var err error
		l, ok, err = j.Claim(bg, w)
		must(t, err)
		if ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("a silent worker keeps its run for ever")
		}
	}
	is(t, j.Append(bg, old, pawl.Record{Kind: pawl.Note}), pawl.ErrLeaseLost)
	must(t, j.Append(bg, l, pawl.Record{Kind: pawl.Note}))
}

func rests(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	l := claim(t, j, "me", now)
	until := now.Add(time.Hour + 123*time.Microsecond)
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Until: until, Pokes: l.Pokes}))
	none(t, j, now.Add(time.Hour))
	l = claim(t, j, "me", until.Add(time.Millisecond))
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Pokes: l.Pokes}))
	none(t, j, now.Add(10000*time.Hour))
}

func poke(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	l := claim(t, j, "me", now)
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Pokes: l.Pokes}))
	must(t, j.Post(bg, "a", pawl.Record{Kind: pawl.Note, Text: "hello"}))
	l = claim(t, j, "me", now)
	must(t, j.Post(bg, "a", pawl.Record{Kind: pawl.Note, Text: "while it is worked on"}))
	n, err := j.Renew(bg, l)
	must(t, err)
	if n == l.Pokes {
		t.Fatal("the worker does not hear of it")
	}
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Pokes: l.Pokes})) // it has not seen the last one
	claim(t, j, "me", now)
}

func once(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	add(t, j, "b")
	must(t, j.Post(bg, "a", pawl.Record{Kind: pawl.Note, Once: "x"}))
	is(t, j.Post(bg, "a", pawl.Record{Kind: pawl.Note, Once: "x"}), pawl.ErrTaken)
	must(t, j.Post(bg, "b", pawl.Record{Kind: pawl.Note, Once: "x"}))
	l := claim(t, j, "me", now)
	is(t, j.Append(bg, l, pawl.Record{Kind: pawl.Note, Text: "not kept"}, pawl.Record{Kind: pawl.Note, Once: "x"}), pawl.ErrTaken)
	recs, err := j.Records(bg, l.Run.ID, 0)
	must(t, err)
	if len(recs) != 2 {
		t.Fatalf("half of it was written: %+v", recs)
	}
}

func waiting(name, key string) pawl.Record {
	return pawl.Record{Kind: pawl.WaitStarted, Path: "w", At: now, Wait: &pawl.Waiting{For: "event", Event: name, Key: key}}
}

func made(e pawl.Event) pawl.Record {
	return pawl.Record{Kind: pawl.WaitOver, Path: "w", Do: "event", Data: e.Data, Ref: e.ID}
}

func events(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	l := claim(t, j, "me", now)
	must(t, j.Append(bg, l, waiting("paid", "7")))
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Pokes: l.Pokes}))
	send := func(id, name, key string, want bool) {
		t.Helper()
		fresh, err := j.Send(bg, pawl.Event{ID: id, Name: name, Key: key, Data: json.RawMessage(`"` + id + `"`), At: now})
		must(t, err)
		if fresh != want {
			t.Fatalf("%s: new is %v", id, fresh)
		}
	}
	send("e1", "paid", "8", true)
	none(t, j, now)
	send("e2", "paid", "7", true)
	send("e2", "paid", "7", false)
	send("e3", "paid", "7", true)
	l = claim(t, j, "me", now)
	ok, err := j.Take(bg, l, "paid", "7", made)
	must(t, err)
	recs, _ := j.Records(bg, "a", 2)
	if !ok || len(recs) != 1 || recs[0].Ref != "e2" || string(recs[0].Data) != `"e2"` {
		t.Fatalf("%v %+v", ok, recs)
	}
	if ok, err = j.Take(bg, l, "paid", "7", made); !ok || err != nil {
		t.Fatal("the second event is gone")
	}
	if ok, err = j.Take(bg, l, "paid", "7", made); ok || err != nil {
		t.Fatal("an event came twice")
	}
	send("e2", "paid", "7", false)
}

func eventFirst(t *testing.T, j pawl.Journal) {
	_, err := j.Send(bg, pawl.Event{ID: "e", Name: "paid", Key: "7", Data: json.RawMessage("1"), At: now})
	must(t, err)
	add(t, j, "a")
	l := claim(t, j, "me", now)
	if ok, err := j.Take(bg, l, "paid", "7", made); !ok || err != nil {
		t.Fatal("the early event is lost", err)
	}
}

func prune(t *testing.T, j pawl.Journal) {
	for _, id := range []string{"a", "b", "c"} {
		add(t, j, id)
	}
	for range 2 {
		l := claim(t, j, "me", now)
		must(t, j.Append(bg, l, pawl.Record{Kind: pawl.RunDone, At: now}))
		must(t, j.Release(bg, l, pawl.Rest{Now: now, Pokes: l.Pokes}))
	}
	all, err := j.Since(bg, 0, 100)
	must(t, err)
	must(t, j.Mark(bg, "studio", all[len(all)-2].Seq))
	if n, err := j.Marked(bg, "studio"); n != all[len(all)-2].Seq || err != nil {
		t.Fatal(n, err)
	}
	if n, err := j.Marked(bg, "nobody"); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	n, err := j.Prune(bg, now)
	must(t, err)
	if n != 0 {
		t.Fatal("a run was removed that is not old enough")
	}
	n, err = j.Prune(bg, now.Add(time.Second))
	must(t, err)
	if n != 1 {
		t.Fatalf("%d runs were removed, want 1: the reader has not seen the other one", n)
	}
	must(t, j.Mark(bg, "studio", all[len(all)-1].Seq))
	if n, err = j.Prune(bg, now.Add(time.Second)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	rs, err := j.List(bg, pawl.Filter{})
	must(t, err)
	if len(rs) != 1 || rs[0].Status != pawl.Open {
		t.Fatalf("%+v", rs)
	}
	last := all[len(all)-1].Seq
	add(t, j, "d")
	left, err := j.Since(bg, last, 100)
	must(t, err)
	if len(left) != 1 || left[0].Seq != last+1 {
		t.Fatalf("the numbers do not go on: %+v", left)
	}
}

func oneWinner(t *testing.T, j pawl.Journal) {
	const runs = 40
	for i := range runs {
		add(t, j, fmt.Sprint("r", i))
	}
	var mu sync.Mutex
	got := []string{}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for {
				l, ok, err := j.Claim(bg, worker(fmt.Sprint("w", i), now))
				if err != nil {
					t.Error(err)
				}
				if !ok {
					return
				}
				mu.Lock()
				got = append(got, l.Run.ID)
				mu.Unlock()
				if err := j.Append(bg, l, pawl.Record{Kind: pawl.Note}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	slices.Sort(got)
	if len(got) != runs || len(slices.Compact(got)) != runs {
		t.Fatalf("%d claims for %d runs", len(got), runs)
	}
}

func clockBack(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	l := claim(t, j, "me", now)
	must(t, j.Release(bg, l, pawl.Rest{Now: now, Until: now.Add(time.Minute), Pokes: l.Pokes}))
	none(t, j, now.Add(-time.Second))
	claim(t, j, "me", now.Add(-24*time.Hour)) // has to be looked at, or it would sleep for a day
}

func large(t *testing.T, j pawl.Journal) {
	add(t, j, "a")
	l := claim(t, j, "me", now)
	big, _ := json.Marshal(string(make([]byte, 700_000))) // more than four megabytes as JSON
	must(t, j.Append(bg, l, pawl.Record{Kind: pawl.Note, Data: big}))
	recs, err := j.Records(bg, "a", 1)
	must(t, err)
	if len(recs) != 1 || len(recs[0].Data) != len(big) {
		t.Fatal("the large value has changed")
	}
}
