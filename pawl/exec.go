package pawl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// exec continues one run in this process.
type exec struct {
	e      *Engine
	def    *definition
	run    Run
	lease  Lease
	ctx    context.Context
	cancel context.CancelCauseFunc

	mu      sync.Mutex
	st      *state
	pokes   int64
	outs    map[string]json.RawMessage
	failing bool
	wake    chan struct{} // closed and replaced when something has arrived
	busy    int           // flows that are not parked
	over    bool          // all of them are parked
	parked  chan struct{} // closed with over
	latest  atomic.Int64  // the highest reading of the clock, in nanoseconds
}

// now reads the clock and remembers the highest reading. The moments at which
// this run wants to go on come from these readings. When the clock is set back
// before the run is put to rest, the rest still tells that they do not fit.
func (x *exec) now() time.Time {
	t := x.e.now()
	for n := t.UnixNano(); ; {
		old := x.latest.Load()
		if n <= old || x.latest.CompareAndSwap(old, n) {
			return t
		}
	}
}

const crashLimit = 5

// put adds records to the journal and to the state.
func (x *exec) put(recs ...Record) error { return x.write(func(*state) []Record { return recs }) }

func (x *exec) write(f func(*state) []Record) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	recs := f(x.st)
	if len(recs) == 0 {
		return nil
	}
	return x.append(recs)
}

// append is called with the lock. Records get their time, their secrets are found.
func (x *exec) append(recs []Record) error {
	x.dress(recs)
	err := x.e.j.Append(context.WithoutCancel(x.ctx), x.lease, recs...)
	for i := 0; err != nil && i < 3 && !errors.Is(err, ErrTaken) && !errors.Is(err, ErrLeaseLost) && !errors.Is(err, errClosed); i++ {
		time.Sleep(100 * time.Millisecond << i)
		// the journal may have been written although it returned an error
		if e := x.sync(); e == nil && x.has(recs[len(recs)-1]) {
			return nil
		}
		err = x.e.j.Append(context.WithoutCancel(x.ctx), x.lease, recs...)
	}
	if e := x.sync(); e != nil && err == nil {
		err = e
	}
	if err != nil && !errors.Is(err, ErrTaken) {
		x.cancel(errHalt)
		if !errors.Is(err, ErrLeaseLost) {
			x.e.opt.Log.Error("pawl: the journal cannot be written", "run", x.run.ID, "err", err)
		}
		return fmt.Errorf("%w: %w", errHalt, err)
	}
	return err
}

func (x *exec) has(r Record) bool {
	recs, err := x.e.j.Records(context.WithoutCancel(x.ctx), x.run.ID, 0)
	return err == nil && slices.ContainsFunc(recs, func(o Record) bool {
		return o.Kind == r.Kind && o.Path == r.Path && o.Try == r.Try && o.Do == r.Do && o.At.Equal(r.At)
	})
}

func (x *exec) dress(recs []Record) {
	for i := range recs {
		r := &recs[i]
		if r.At.IsZero() {
			r.At = x.now()
		}
		p := x.def.places[place(r.Path)]
		private := p != nil && p.opt.private
		switch r.Kind {
		case StepStarted, WaitStarted:
			if p != nil {
				r.Hide = hide(p.inS, private, r.Data, x.st.secrets)
			}
		case StepDone, WaitOver:
			if p != nil {
				r.Hide = hide(p.outS, private, r.Data, x.st.secrets)
			}
		case CallDone:
			r.Hide = hide(nil, private || r.Final, r.Data, x.st.secrets)
			r.Final = false
		case RunDone:
			r.Hide = hide(x.def.p.outS, false, r.Data, x.st.secrets)
		}
		known := x.st.secrets
		if len(r.Hide) > 0 { // an error text or a note in the same breath
			known = map[string]bool{}
			for k := range x.st.secrets {
				known[k] = true
			}
			secretsIn(r.Data, r.Hide, known)
		}
		r.Text = mask(cutText(r.Text, 8000), known)
		if r.Wait != nil {
			r.Wait.Secret = holds(r.Wait.Key, known)
		}
		if q := r.Wait; q != nil && q.Question != nil {
			q.Question.Title, q.Question.Text = mask(cutText(q.Question.Title, 200), known), mask(cutText(q.Question.Text, 8000), known)
		}
	}
}

// sync reads what others have added to the run. It is called with the lock.
func (x *exec) sync() error {
	recs, err := x.e.j.Records(context.WithoutCancel(x.ctx), x.run.ID, x.st.n)
	if err != nil {
		return err
	}
	had := x.st.stop != nil
	for _, r := range recs {
		x.st.apply(r)
	}
	if x.st.stop != nil && !had && x.st.failing == nil {
		x.cancel(errStop)
	}
	return nil
}

// poke is called when something has arrived from outside.
func (x *exec) poke(pokes int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if pokes > 0 {
		x.pokes = pokes
	}
	if x.sync() == nil {
		close(x.wake)
		x.wake = make(chan struct{})
	}
}

func (x *exec) keep(path string, out json.RawMessage) {
	x.mu.Lock()
	x.outs[path] = out
	x.mu.Unlock()
}

// find looks for the output of a named step, first in the same round or branch, then further out.
func (x *exec) find(from, name string) (json.RawMessage, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for {
		i := strings.LastIndex(from, "/")
		if b, ok := x.outs[from[:i+1]+name]; ok {
			return b, true
		}
		if i < 0 {
			return nil, false
		}
		from = from[:i]
	}
}

// park waits inside of a branch while other branches of the run are at work.
// When nobody is at work any more, the whole run rests.
func (x *exec) park(until time.Time) error {
	x.mu.Lock()
	x.busy--
	if x.busy == 0 {
		x.over = true
		close(x.parked)
	}
	wake, end := x.wake, &rest{until}
	x.mu.Unlock()
	began := x.now()
	for {
		pause := time.Second
		if !until.IsZero() {
			pause = min(pause, max(0, until.Sub(x.now())))
		}
		t := time.NewTimer(pause)
		fired := false
		select {
		case <-x.parked:
			t.Stop()
			return end
		case <-x.ctx.Done():
			fired = true
		case <-wake:
			fired = true
		case <-t.C:
			now := x.now()
			// looked at again as well when the clock was set back
			fired = !until.IsZero() && (!now.Before(until) || now.Before(began.Add(-2*time.Second)))
		}
		t.Stop()
		if !fired {
			continue
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		if x.over {
			return end
		}
		x.busy++
		return nil
	}
}

// fan runs n flows, at most limit at the same time.
func (x *exec) fan(n, limit int, f func(i int) (json.RawMessage, error)) (json.RawMessage, error) {
	outs, errs := make([]json.RawMessage, n), make([]error, n)
	if n > 0 {
		workers := min(n, limit)
		x.mu.Lock()
		x.busy += workers - 1 // the first one works in place of this goroutine
		x.mu.Unlock()
		var wg sync.WaitGroup
		var mu sync.Mutex
		next, left := 0, workers
		for range workers {
			wg.Go(func() {
				for {
					mu.Lock()
					i := next
					next++
					mu.Unlock()
					if i < n {
						outs[i], errs[i] = f(i)
						if _, resting := errors.AsType[*rest](errs[i]); !resting {
							continue
						}
						return // the run is over for now, and nobody counts any more
					}
					mu.Lock()
					left--
					last := left == 0
					mu.Unlock()
					if !last {
						x.mu.Lock()
						if x.busy--; x.busy == 0 && !x.over {
							x.over = true
							close(x.parked)
						}
						x.mu.Unlock()
					}
					return
				}
			})
		}
		wg.Wait()
	}
	if err := worst(errs); err != nil {
		return nil, err
	}
	return write(outs)
}

// worst chooses the error that decides: the end of the work first, then a failure, then a rest with the earliest wake.
func worst(errs []error) error {
	var failed, sibling error
	var early *rest
	for _, err := range errs {
		r, resting := errors.AsType[*rest](err)
		switch {
		case err == nil:
		case isEnd(err):
			return err
		case resting:
			if early == nil || early.wake.IsZero() || !r.wake.IsZero() && r.wake.Before(early.wake) {
				early = r
			}
		case errors.Is(err, errSibling):
			sibling = err
		case failed == nil:
			failed = err
		}
	}
	switch {
	case failed != nil:
		return failed
	case sibling != nil:
		return sibling
	case early != nil:
		return early
	}
	return nil
}

// begin checks whether new work may begin.
func (x *exec) begin() error {
	if x.ctx.Err() != nil {
		return context.Cause(x.ctx)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case x.st.stop != nil:
		return errStop
	case x.failing:
		return errSibling
	case x.e.closing.Load():
		return errClosing
	}
	return nil
}

func (x *exec) fail(path, text string) error {
	x.mu.Lock()
	x.failing = true
	x.mu.Unlock()
	return &StepError{path, text}
}

// get copies the state of a step.
func (x *exec) get(path string) stepState {
	x.mu.Lock()
	defer x.mu.Unlock()
	return *x.st.step(path)
}

// step carries one step to its end, over as many tries and restarts as it takes.
func (x *exec) step(p *part, path string, in json.RawMessage, f func(*Ctx) (json.RawMessage, error)) (json.RawMessage, error) {
	for {
		st := x.get(path)
		switch st.kind {
		case StepDone:
			return st.out, nil
		case StepFailed:
			if st.do == "final" {
				return nil, x.fail(path, st.text)
			}
			// a pause that is longer than it can be means that the clock was set back
			if left := st.next.Sub(x.now()); left > 0 && left <= st.pause {
				if err := x.begin(); err != nil {
					return nil, err
				}
				if err := x.park(st.next); err != nil {
					return nil, err
				}
				continue
			}
		case StepUnknown:
			if err := x.begin(); err != nil {
				return nil, err
			}
			if err := x.park(time.Time{}); err != nil {
				return nil, err
			}
			continue
		case StepStarted:
			if p.opt.once {
				if err := x.put(Record{Kind: StepUnknown, Path: path, Try: st.tries, Text: "the program ended during the step"}); err != nil {
					return nil, err
				}
				continue
			}
			if st.crashes+1 >= crashLimit {
				text := fmt.Sprintf("the program ended %d times in a row during this step", crashLimit)
				if err := x.put(Record{Kind: StepFailed, Path: path, Try: st.tries, Text: text, Final: true}); err != nil {
					return nil, err
				}
				continue
			}
		}
		if err := x.begin(); err != nil {
			return nil, err
		}
		if err := x.try(p, path, st, in, f); err != nil {
			return nil, err
		}
	}
}

func (x *exec) try(p *part, path string, st stepState, in json.RawMessage, f func(*Ctx) (json.RawMessage, error)) error {
	try := st.tries + 1
	r := Record{Kind: StepStarted, Path: path, Try: try}
	if st.in == nil {
		r.Data = in
	}
	x.e.point("before step")
	if err := x.put(r); err != nil {
		return err
	}
	x.e.point("step started")
	c := &Ctx{Context: x.ctx, x: x, path: path, try: try}
	if p.opt.timeout > 0 {
		var end context.CancelFunc
		c.Context, end = context.WithTimeout(x.ctx, p.opt.timeout)
		defer end()
	}
	out, err := guard(func() (json.RawMessage, error) {
		defer x.e.trace(x.run.ID, path)
		return f(c)
	})
	x.e.point("step returned")
	c.mu.Lock()
	unknown := c.unknown
	c.mu.Unlock()
	if unknown {
		return nil // the record of the call has said so already
	}
	if err == nil {
		err = x.e.fits(out)
	}
	if err == nil {
		if err = x.put(Record{Kind: StepDone, Path: path, Try: try, Data: out, Used: c.take()}); err == nil {
			x.e.point("step recorded")
		}
		return err
	}
	if errors.Is(err, errHalt) || errors.Is(err, ErrLeaseLost) {
		return errHalt
	}
	text, cls := err.Error(), classOf(err)
	if text == "" {
		text = "an error without a text"
	}
	if p.opt.once && cls == plain {
		return x.put(Record{Kind: StepUnknown, Path: path, Try: try, Text: text, Used: c.take()})
	}
	if x.ctx.Err() != nil && cls != permanent { // interrupted from outside: this is not a failure of the step
		why := context.Cause(x.ctx)
		if e := x.put(Record{Kind: StepBroken, Path: path, Try: try, Text: why.Error(), Used: c.take()}); e != nil {
			return e
		}
		return why
	}
	return x.failed(p, st.fails, Record{Kind: StepFailed, Path: path, Try: try, Text: text, Used: c.take()}, err)
}

// failed writes a failure, with the time of the next try or as the last one.
func (x *exec) failed(p *part, fails int, r Record, cause error) error {
	r.Final = classOf(cause) == permanent || fails+1 >= p.opt.tries
	if !r.Final {
		r.Pause = p.opt.first << min(fails, 40)
		if r.Pause > p.opt.most || r.Pause < 0 {
			r.Pause = p.opt.most
		}
		if c, ok := errors.AsType[*classed](cause); ok && c.after > 0 {
			r.Pause = max(r.Pause, c.after)
		}
		t := x.now().Add(r.Pause)
		r.Next = &t
	}
	return x.put(r)
}

// wait rests until a time has come, an event is there or a question is answered.
func (x *exec) wait(p *part, path string, what func(now time.Time) (*Waiting, error)) (json.RawMessage, error) {
	for {
		st := x.get(path)
		switch {
		case st.kind == WaitOver && st.do == "late" && x.def.places[place(path)].soft:
			return nil, &StepError{path, ErrLate.Error()}
		case st.kind == WaitOver && st.do == "late":
			return nil, x.fail(path, ErrLate.Error())
		case st.kind == WaitOver:
			return st.out, nil
		case st.kind == StepFailed:
			return nil, x.fail(path, st.text)
		}
		if err := x.begin(); err != nil {
			return nil, err
		}
		now := x.now()
		if st.kind != WaitStarted {
			var w *Waiting
			_, err := guard(func() (_ json.RawMessage, err error) { w, err = what(now); return nil, err })
			if err == nil && len(w.Key) > 1000 {
				err = errors.New("the key of an event has more than 1,000 bytes")
			}
			if err != nil {
				if err = x.put(Record{Kind: StepFailed, Path: path, Text: err.Error(), Final: true}); err != nil {
					return nil, err
				}
				continue
			}
			w.Set = now
			if p.opt.within > 0 && w.For != "time" {
				t := now.Add(p.opt.within)
				w.Until, w.Length = &t, p.opt.within
			}
			if err := x.put(Record{Kind: WaitStarted, Path: path, Wait: w}); err != nil {
				return nil, err
			}
			x.e.point("wait started")
			continue
		}
		w := *st.wait
		if w.Length > 0 && now.Before(w.Set.Add(-2*time.Second)) {
			// the clock was set back to before the wait began: a pause of an hour stays a pause of an hour
			t := now.Add(w.Length)
			w.Set, w.Until = now, &t
			if err := x.put(Record{Kind: WaitStarted, Path: path, Wait: &w, Text: "the clock was set back, the wait begins again"}); err != nil {
				return nil, err
			}
			continue
		}
		if w.For == "event" {
			x.mu.Lock()
			ok, err := x.e.j.Take(context.WithoutCancel(x.ctx), x.lease, w.Event, w.Key, func(ev Event) Record {
				r := []Record{{Kind: WaitOver, Path: path, Do: "event", Data: ev.Data, Ref: ev.ID}}
				x.dress(r)
				return r[0]
			})
			if err == nil {
				err = x.sync()
			}
			x.mu.Unlock()
			if err != nil {
				x.cancel(errHalt)
				return nil, fmt.Errorf("%w: %w", errHalt, err)
			}
			if ok {
				x.e.point("event taken")
				if err := x.checkEvent(p, path); err != nil {
					return nil, err
				}
				continue
			}
		}
		var until time.Time
		if w.Until != nil {
			until = *w.Until
			if !now.Before(until) {
				r := Record{Kind: WaitOver, Path: path, Do: "time"}
				if w.For != "time" {
					r.Do, r.Once = "late", "answer:"+path
				}
				if err := x.put(r); err != nil && !errors.Is(err, ErrTaken) {
					return nil, err
				}
				continue
			}
		}
		if err := x.park(until); err != nil {
			return nil, err
		}
	}
}

// checkEvent fails the step when the message does not have the right form.
func (x *exec) checkEvent(p *part, path string) error {
	st := x.get(path)
	err := p.outS.Check(st.out)
	if err == nil {
		return nil
	}
	return x.put(Record{Kind: StepFailed, Path: path, Text: "the event does not have the right form: " + err.Error(), Final: true})
}

// choose asks once and remembers the answer.
func (x *exec) choose(path string, f func() (string, error)) (string, error) {
	for {
		st := x.get(path)
		switch st.kind {
		case Chosen:
			var s string
			return s, json.Unmarshal(st.out, &s)
		case StepFailed:
			return "", x.fail(path, st.text)
		}
		if err := x.begin(); err != nil {
			return "", err
		}
		b, err := guard(func() (json.RawMessage, error) {
			s, err := f()
			if err != nil {
				return nil, err
			}
			return write(s)
		})
		r := Record{Kind: Chosen, Path: path, Data: b}
		if err != nil {
			r = Record{Kind: StepFailed, Path: path, Text: err.Error(), Final: true}
		}
		if err := x.put(r); err != nil {
			return "", err
		}
	}
}

// pure runs a small function of the user whose result is made anew after a restart.
func (x *exec) pure(path string, f func() (json.RawMessage, error)) (json.RawMessage, error) {
	if st := x.get(path); st.kind == StepFailed {
		return nil, x.fail(path, st.text)
	}
	out, err := guard(f)
	if err == nil {
		err = x.e.fits(out)
	}
	if err == nil {
		return out, nil
	}
	if e := x.put(Record{Kind: StepFailed, Path: path, Text: err.Error(), Final: true}); e != nil {
		return nil, e
	}
	return nil, x.fail(path, err.Error())
}

// lost is for a journal that does not fit the code any more.
func (x *exec) lost(path, text string) error {
	if err := x.put(Record{Kind: StepFailed, Path: path, Text: text, Final: true}); err != nil {
		return err
	}
	return x.fail(path, text)
}

// advance continues the run as far as it gets and says until when it rests. ok is false when the lease is gone.
func (x *exec) advance() (until time.Time, ok bool) {
	x.mu.Lock()
	failing, stop, in := x.st.failing, x.st.stop, x.st.input
	x.mu.Unlock()
	if failing == nil && stop == nil {
		out, err := x.def.p.run(x, "", in)
		if err == nil {
			err = x.put(Record{Kind: RunDone, Data: out})
			if err == nil {
				return time.Time{}, true
			}
		}
		if r, resting := errors.AsType[*rest](err); resting {
			return r.wake, true
		}
		x.mu.Lock()
		stopped := x.st.stop != nil
		x.mu.Unlock()
		switch {
		case errors.Is(err, ErrLeaseLost):
			return time.Time{}, false
		case isEnd(err) && !stopped, errors.Is(err, errHalt):
			return x.now(), !errors.Is(context.Cause(x.ctx), ErrLeaseLost)
		case !stopped:
			r := Record{Kind: RunFailing, Text: err.Error()}
			if e, ok := errors.AsType[*StepError](err); ok {
				r.Path, r.Text = e.Path, e.Text
			}
			if x.put(r) != nil {
				return x.now(), false
			}
		}
	}
	return x.end()
}

// end undoes finished steps and closes the run.
func (x *exec) end() (time.Time, bool) {
	x.mu.Lock()
	failing, stop := x.st.failing, x.st.stop
	order := slices.Clone(x.st.order)
	x.mu.Unlock()
	// the context of the steps may have ended with the stop
	ctx, cancel := context.WithCancelCause(x.e.hard)
	defer cancel(nil)
	x.mu.Lock()
	x.ctx, x.cancel = ctx, cancel
	x.mu.Unlock()
	bad := []string{}
	if failing != nil || stop.Undo {
		for _, path := range slices.Backward(order) {
			p, st := x.def.places[place(path)], x.get(path)
			if p == nil || p.undo == nil || st.copied {
				continue
			}
			until, ok, err := x.undo(p, path, st)
			if err != nil {
				return x.now(), !errors.Is(err, ErrLeaseLost)
			}
			if !until.IsZero() {
				return until, true
			}
			if !ok {
				bad = append(bad, path)
			}
		}
	}
	r := Record{Kind: RunStopped}
	if failing != nil {
		r = Record{Kind: RunFailed, Path: failing.Path, Text: failing.Text}
	} else {
		r.Text, r.By = stop.Text, stop.By
	}
	if len(bad) > 0 {
		r.Text += " (could not be undone: " + strings.Join(bad, ", ") + ")"
	}
	return time.Time{}, x.put(r) == nil
}

func (x *exec) undo(p *part, path string, done stepState) (until time.Time, ok bool, err error) {
	for {
		x.mu.Lock()
		var u stepState
		if s := x.st.undone[path]; s != nil {
			u = *s
		}
		x.mu.Unlock()
		switch u.kind {
		case UndoDone:
			return time.Time{}, true, nil
		case UndoFailed:
			if u.do == "final" {
				return time.Time{}, false, nil
			}
			if left := u.next.Sub(x.now()); left > 0 && left <= u.pause {
				return u.next, true, nil
			}
		case UndoStarted:
			if u.crashes+1 >= crashLimit {
				if err := x.put(Record{Kind: UndoFailed, Path: path, Try: u.tries, Text: "the program ended again and again while this was undone", Final: true}); err != nil {
					return time.Time{}, false, err
				}
				continue
			}
		}
		if x.e.closing.Load() {
			return time.Time{}, false, errClosing
		}
		try := u.tries + 1
		if err := x.put(Record{Kind: UndoStarted, Path: path, Try: try}); err != nil {
			return time.Time{}, false, err
		}
		x.e.point("undo started")
		c := &Ctx{Context: x.ctx, x: x, path: path, try: try, call: "undo"}
		if p.opt.timeout > 0 {
			var end context.CancelFunc
			c.Context, end = context.WithTimeout(x.ctx, p.opt.timeout)
			defer end()
		}
		_, uerr := guard(func() (json.RawMessage, error) {
			defer x.e.trace(x.run.ID, path)
			return nil, p.undo(c, done.in, done.out)
		})
		x.e.point("undo returned")
		if uerr == nil {
			if err := x.put(Record{Kind: UndoDone, Path: path, Try: try, Used: c.take()}); err != nil {
				return time.Time{}, false, err
			}
			continue
		}
		if err := x.failed(p, u.fails, Record{Kind: UndoFailed, Path: path, Try: try, Text: uerr.Error(), Used: c.take()}, uerr); err != nil {
			return time.Time{}, false, err
		}
	}
}

// trace writes the place of a panic to the log of the program. The journal only gets its text.
func (e *Engine) trace(run, path string) {
	if v := recover(); v != nil {
		e.opt.Log.Error("pawl: a step has panicked", "run", run, "step", path, "panic", v, "stack", string(debug.Stack()))
		panic(v)
	}
}
