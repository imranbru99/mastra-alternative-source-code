package pawl

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Options of an Engine. The zero value is good for most programs.
type Options struct {
	Name     string           // shown in notes and in the studio, default "pawl"
	AtOnce   int              // runs that are worked on at the same time, default 16. A run that waits does not count
	Poll     time.Duration    // how often the journal is asked for work, default 250 ms
	Silent   time.Duration    // when a process that shows no sign of life loses its runs, default 15 s
	Grace    time.Duration    // how long Work lets steps go on after its context has ended, default 5 s
	MaxValue int              // the longest input or output of a step as JSON, default 4 MiB
	Now      func() time.Time // the clock, default time.Now
	Log      *slog.Logger     // default slog.Default()
}

// Engine runs workflows whose state is in a journal. There is no global state:
// a program can have several engines, and several processes can work on one
// journal that allows it.
type Engine struct {
	j       Journal
	opt     Options
	id      string
	mu      sync.Mutex
	defs    []*definition
	active  map[string]*exec
	kick    chan struct{}
	working atomic.Bool
	closing atomic.Bool
	hard    context.Context
	test    func(string) // only set by the tests of this package
}

// New makes an engine. Add workflows to it and call Work.
func New(j Journal, opt Options) *Engine {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&opt.Poll, 250*time.Millisecond)
	def(&opt.Silent, 15*time.Second)
	def(&opt.Grace, 5*time.Second)
	if opt.Name == "" {
		opt.Name = "pawl"
	}
	if opt.AtOnce <= 0 {
		opt.AtOnce = 16
	}
	if opt.MaxValue <= 0 {
		opt.MaxValue = 4 << 20
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	return &Engine{j: j, opt: opt, id: rand.Text(), active: map[string]*exec{}, kick: make(chan struct{}, 1), hard: context.Background()}
}

// Journal returns the journal of the engine.
func (e *Engine) Journal() Journal { return e.j }

// Name returns the name from the options.
func (e *Engine) Name() string { return e.opt.Name }

// now has no monotonic part, because all times are compared with times from the journal.
func (e *Engine) now() time.Time { return e.opt.Now().Round(0).UTC() }

func (e *Engine) point(s string) {
	if e.test != nil {
		e.test(s)
	}
}

func (e *Engine) fits(b json.RawMessage) error {
	if len(b) > e.opt.MaxValue {
		return Permanentf("the value has %d bytes as JSON and the limit is %d: keep large things in files or a store of their own and hand on their names", len(b), e.opt.MaxValue)
	}
	return nil
}

// Add makes workflows known. It returns every mistake in their definitions. Add
// old versions too, as long as runs of them are open.
func (e *Engine) Add(ws ...Definition) error {
	var errs []error
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, w := range ws {
		d := w.definition()
		if d == nil {
			errs = append(errs, errors.New("pawl: a workflow is empty: make it with pawl.Define"))
			continue
		}
		if d.err != nil {
			errs = append(errs, fmt.Errorf("pawl: workflow %q: %w", d.name, d.err))
			continue
		}
		if slices.ContainsFunc(e.defs, func(o *definition) bool { return o.name == d.name && o.version == d.version }) {
			errs = append(errs, fmt.Errorf("pawl: workflow %q has version %d twice", d.name, d.version))
			continue
		}
		e.defs = append(e.defs, d)
	}
	return errors.Join(errs...)
}

// Graphs describes the workflows of the engine.
func (e *Engine) Graphs() []Graph {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []Graph{}
	for _, d := range e.defs {
		out = append(out, d.graph())
	}
	return out
}

func (e *Engine) codes() []Code {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []Code{}
	for _, d := range e.defs {
		out = append(out, Code{d.name, d.version, d.shape})
	}
	for _, d := range e.defs {
		for _, v := range d.continues {
			out = append(out, Code{d.name, v, ""})
		}
	}
	return out
}

// find returns the code for a run: the version it began with if it is there, else one that continues it.
func (e *Engine) find(r Run) *definition {
	e.mu.Lock()
	defer e.mu.Unlock()
	var best *definition
	for _, d := range e.defs {
		if d.name != r.Workflow {
			continue
		}
		if d.version == r.Version && d.shape == r.Shape {
			return d
		}
		if slices.Contains(d.continues, r.Version) && (best == nil || d.version > best.version) {
			best = d
		}
	}
	return best
}

func (e *Engine) newest(name string) *definition {
	e.mu.Lock()
	defer e.mu.Unlock()
	var best *definition
	for _, d := range e.defs {
		if d.name == name && (best == nil || d.version > best.version) {
			best = d
		}
	}
	return best
}

// Orphans returns open runs of the workflows of this engine for which it has no
// fitting code: their version was not added, or its steps have changed.
func (e *Engine) Orphans(ctx context.Context) ([]Run, error) {
	out := []Run{}
	names := map[string]bool{}
	for _, c := range e.codes() {
		if names[c.Workflow] {
			continue
		}
		names[c.Workflow] = true
		rs, err := e.j.List(ctx, Filter{Workflow: c.Workflow, Status: Open, Limit: 10000})
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if e.find(r) == nil {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// Work continues runs until ctx ends. Then it begins nothing new, gives steps
// the time in Options.Grace, ends their contexts and returns. Everything that
// was not finished goes on with the next call of Work, in this process or in
// another one. Work can be called once for an engine.
func (e *Engine) Work(ctx context.Context) error {
	if !e.working.CompareAndSwap(false, true) {
		return errors.New("pawl: Work was already called for this engine")
	}
	hard, cancel := context.WithCancelCause(context.Background())
	defer cancel(errClosing)
	e.hard = hard
	if rs, err := e.Orphans(ctx); err == nil && len(rs) > 0 {
		e.opt.Log.Warn("pawl: open runs have no fitting code here, add their version or say Continues", "runs", len(rs), "first", rs[0].ID, "workflow", rs[0].Workflow, "version", rs[0].Version)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, e.opt.AtOnce)
	trouble := 0
	for ctx.Err() == nil {
		pause := e.opt.Poll
	claim:
		for ctx.Err() == nil {
			select {
			case slots <- struct{}{}:
			default:
				break claim
			}
			l, ok, err := e.j.Claim(ctx, Worker{ID: e.id, Now: e.now(), Codes: e.codes(), Silent: e.opt.Silent})
			if err != nil || !ok {
				<-slots
				if err != nil && ctx.Err() == nil {
					trouble = min(trouble+1, 6)
					pause = e.opt.Poll << trouble
					e.opt.Log.Error("pawl: the journal cannot be read", "err", err)
				}
				break
			}
			trouble = 0
			wg.Go(func() {
				defer func() { <-slots; e.nudge("") }()
				e.carry(l)
			})
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
		case <-e.kick:
		case <-t.C:
		}
		t.Stop()
	}
	e.closing.Store(true)
	e.mu.Lock()
	for _, x := range e.active {
		go x.poke(0)
	}
	e.mu.Unlock()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-time.After(e.opt.Grace):
	}
	cancel(errClosing)
	select {
	case <-done:
		return nil
	case <-time.After(e.opt.Grace):
		return errors.New("pawl: some steps did not end when their context did, they were left behind")
	}
}

// carry works on one run until it is over or rests.
func (e *Engine) carry(l Lease) {
	bg := context.Background()
	recs, err := e.j.Records(bg, l.Run.ID, 0)
	d := e.find(l.Run)
	if err != nil || d == nil {
		e.opt.Log.Error("pawl: a run cannot be read", "run", l.Run.ID, "err", err)
		_ = e.j.Release(bg, l, Rest{Now: e.now(), Until: e.now().Add(time.Minute), Pokes: l.Pokes})
		return
	}
	x := &exec{e: e, def: d, run: l.Run, lease: l, st: fold(recs), pokes: l.Pokes, outs: map[string]json.RawMessage{}, wake: make(chan struct{}), busy: 1, parked: make(chan struct{})}
	x.ctx, x.cancel = context.WithCancelCause(e.hard)
	stop := x.cancel
	defer stop(nil)
	e.mu.Lock()
	e.active[l.Run.ID] = x
	e.mu.Unlock()
	over := make(chan struct{})
	var watch sync.WaitGroup
	watch.Go(func() {
		t := time.NewTicker(min(time.Second, e.opt.Silent/4))
		defer t.Stop()
		for {
			select {
			case <-over:
				return
			case <-t.C:
			}
			n, err := e.j.Renew(bg, l)
			x.mu.Lock()
			cancel, seen := x.cancel, x.pokes
			x.mu.Unlock()
			if errors.Is(err, ErrLeaseLost) {
				cancel(ErrLeaseLost)
				return
			}
			if err == nil && n != seen {
				x.poke(n)
			}
		}
	})
	until, ok := x.advance()
	close(over)
	watch.Wait()
	e.mu.Lock()
	delete(e.active, l.Run.ID)
	e.mu.Unlock()
	x.mu.Lock()
	pokes := x.pokes
	x.mu.Unlock()
	if ok {
		x.now()
		err = e.j.Release(bg, l, Rest{Now: time.Unix(0, x.latest.Load()).UTC(), Until: until, Pokes: pokes})
	}
	if err != nil && !errors.Is(err, ErrLeaseLost) && !errors.Is(err, errClosed) {
		e.opt.Log.Error("pawl: a run could not be given back, it goes on after the time of silence", "run", l.Run.ID, "err", err)
	}
}

// nudge tells a run in this process that something has arrived, or the loop that there is work.
func (e *Engine) nudge(run string) {
	e.mu.Lock()
	x := e.active[run]
	e.mu.Unlock()
	if x != nil {
		x.poke(0)
	}
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

type startOptions struct{ id, by string }

// StartOption changes how a run is started.
type StartOption func(*startOptions)

// ID gives the run a name of your own, such as "order-1207". Starting the same
// name again does nothing and is not an error, so a message that arrives twice
// starts one run.
func ID(id string) StartOption { return func(o *startOptions) { o.id = id } }

// By notes who has started the run.
func By(name string) StartOption { return func(o *startOptions) { o.by = name } }

// Start begins a run and returns its ID. When Start has returned, the run is in
// the journal and will be carried out, now or after the next start of the program.
func (w Workflow[I, O]) Start(ctx context.Context, e *Engine, in I, opts ...StartOption) (string, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return "", fmt.Errorf("pawl: the input cannot be written as JSON: %w", err)
	}
	return e.start(ctx, w.d, b, opts)
}

// StartJSON begins a run of the newest version of a workflow with an input that
// comes from outside. The input is checked against the type of the workflow.
func (e *Engine) StartJSON(ctx context.Context, workflow string, in json.RawMessage, opts ...StartOption) (string, error) {
	d := e.newest(workflow)
	if d == nil {
		return "", fmt.Errorf("pawl: there is no workflow %q here", workflow)
	}
	if err := d.p.inS.Check(in); err != nil {
		return "", fmt.Errorf("pawl: the input does not fit: %w", err)
	}
	return e.start(ctx, d, in, opts)
}

func checkID(id string) error {
	if id == "" || len(id) > 200 || strings.ContainsFunc(id, unicode.IsControl) || strings.ToValidUTF8(id, "") != id {
		return errors.New("pawl: the ID of a run is empty, longer than 200 bytes or not plain text")
	}
	return nil
}

func (e *Engine) start(ctx context.Context, d *definition, in json.RawMessage, opts []StartOption) (string, error) {
	o := startOptions{id: rand.Text()}
	for _, f := range opts {
		f(&o)
	}
	if err := checkID(o.id); err != nil {
		return "", err
	}
	if d == nil || !slices.ContainsFunc(e.codes(), func(c Code) bool { return c == Code{d.name, d.version, d.shape} }) {
		return "", errors.New("pawl: the workflow was not added to this engine")
	}
	if err := e.fits(in); err != nil {
		return "", fmt.Errorf("pawl: %w", err)
	}
	now := e.now()
	r := Run{ID: o.id, Workflow: d.name, Version: d.version, Shape: d.shape, Status: Open, Created: now}
	return e.create(ctx, r, []Record{{Kind: RunStarted, At: now, Data: in, Hide: hide(d.p.inS, false, in, nil), By: cutText(o.by, 200), Workflow: d.name, Version: d.version}})
}

func (e *Engine) create(ctx context.Context, r Run, recs []Record) (string, error) {
	have, fresh, err := e.j.Create(ctx, r, recs)
	if err != nil {
		return "", err
	}
	if !fresh && have.Workflow != r.Workflow {
		return "", fmt.Errorf("pawl: the run %q exists and belongs to the workflow %q", r.ID, have.Workflow)
	}
	e.nudge("")
	return r.ID, nil
}

// Wait returns the result of a run as soon as it is there. For a run that has
// failed the error is ErrFailed, for one that was stopped ErrStopped, each with its reason.
func (w Workflow[I, O]) Wait(ctx context.Context, e *Engine, id string) (O, error) {
	var out O
	for pause := 5 * time.Millisecond; ; pause = min(pause*2, 250*time.Millisecond) {
		r, err := e.j.Get(ctx, id)
		if err != nil {
			return out, err
		}
		if r.Status == Open {
			select {
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(pause):
				continue
			}
		}
		recs, err := e.j.Records(ctx, id, 0)
		if err != nil {
			return out, err
		}
		s := fold(recs)
		switch s.status {
		case Failed:
			return out, fmt.Errorf("%w: %s: %s", ErrFailed, s.failing.Path, s.error)
		case Stopped:
			return out, fmt.Errorf("%w: %s", ErrStopped, s.error)
		}
		return out, json.Unmarshal(s.output, &out)
	}
}

// Send hands an event to the run that waits for this name and key, or keeps it
// until one does. An event with the ID of an earlier one is dropped, and fresh
// is false. Give the ID that the sender of the message uses, so that a message
// that arrives twice counts once. When Send has returned, the event is in the journal.
func (e *Engine) Send(ctx context.Context, id, name, key string, data any) (fresh bool, err error) {
	if err := checkID(id); err != nil {
		return false, errors.New("pawl: the ID of an event is empty, longer than 200 bytes or not plain text")
	}
	b, err := json.Marshal(data)
	if err != nil {
		return false, fmt.Errorf("pawl: the event cannot be written as JSON: %w", err)
	}
	if err := e.fits(b); err != nil {
		return false, fmt.Errorf("pawl: %w", err)
	}
	fresh, err = e.j.Send(ctx, Event{ID: id, Name: name, Key: key, Data: b, At: e.now()})
	if err == nil && fresh {
		e.mu.Lock()
		xs := []*exec{}
		for _, x := range e.active {
			xs = append(xs, x)
		}
		e.mu.Unlock()
		for _, x := range xs {
			x.poke(0)
		}
		e.nudge("")
	}
	return fresh, err
}

// load reads an open run and its state.
func (e *Engine) load(ctx context.Context, id string) (Run, *definition, *state, error) {
	r, err := e.j.Get(ctx, id)
	if err != nil {
		return r, nil, nil, err
	}
	if r.Status != Open {
		return r, nil, nil, ErrEnded
	}
	recs, err := e.j.Records(ctx, id, 0)
	if err != nil {
		return r, nil, nil, err
	}
	d := e.find(r)
	if d == nil {
		return r, nil, nil, fmt.Errorf("pawl: there is no code here for version %d of %q", r.Version, r.Workflow)
	}
	return r, d, fold(recs), nil
}

func (e *Engine) post(ctx context.Context, run string, r Record) error {
	r.At, r.By, r.Text = e.now(), cutText(r.By, 200), cutText(r.Text, 4000)
	err := e.j.Post(ctx, run, r)
	if err == nil {
		e.nudge(run)
	}
	return err
}

// Answer answers the question at a place of a run. The first answer counts, a
// second one gets ErrTaken. The value has to fit the type of the question.
func (e *Engine) Answer(ctx context.Context, run, path string, value any, by string) error {
	_, d, s, err := e.load(ctx, run)
	if err != nil {
		return err
	}
	st, p := s.steps[path], d.places[place(path)]
	if st != nil && st.kind == WaitOver {
		return ErrTaken
	}
	if st == nil || p == nil || st.kind != WaitStarted || st.wait.For != "answer" || s.failing != nil || s.stop != nil {
		return ErrNotWaiting
	}
	if st.wait.Until != nil && !e.now().Before(*st.wait.Until) {
		return fmt.Errorf("pawl: %w: the time for an answer is over", ErrNotWaiting)
	}
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("pawl: the answer cannot be written as JSON: %w", err)
	}
	if err := p.form.Check(b); err != nil {
		return fmt.Errorf("pawl: the answer does not fit: %w", err)
	}
	if err := e.fits(b); err != nil {
		return fmt.Errorf("pawl: %w", err)
	}
	return e.post(ctx, run, Record{Kind: WaitOver, Path: path, Do: "answer", Data: b, Hide: hide(p.outS, p.opt.private, b, s.secrets), By: by, Once: "answer:" + path})
}

// Decision settles an unknown outcome.
type Decision struct {
	do    string
	value any
	why   string
}

// Again says that the step or call had no effect and is to be made again.
func Again() Decision { return Decision{do: "again"} }

// Use says that the step or call has succeeded, and with what result.
func Use(value any) Decision { return Decision{do: "use", value: value} }

// GiveUp lets the step fail for good.
func GiveUp(why string) Decision { return Decision{do: "fail", why: why} }

// Resolve settles a step with Once whose outcome is unknown.
func (e *Engine) Resolve(ctx context.Context, run, path string, d Decision, by string) error {
	_, def, s, err := e.load(ctx, run)
	if err != nil {
		return err
	}
	st, p := s.steps[path], def.places[place(path)]
	if st == nil || p == nil || st.kind != StepUnknown || s.failing != nil || s.stop != nil {
		return ErrNotWaiting
	}
	r := Record{Kind: Decided, Path: path, Do: d.do, By: by, Ref: st.do, Once: fmt.Sprintf("decide:%s:%d:%s", path, st.tries, st.do)}
	switch d.do {
	case "again":
	case "fail":
		if r.Text = d.why; r.Text == "" {
			r.Text = "given up, because the outcome is unknown"
		}
		r.Text = mask(r.Text, s.secrets)
	case "use":
		if r.Data, err = json.Marshal(d.value); err != nil {
			return fmt.Errorf("pawl: the result cannot be written as JSON: %w", err)
		}
		if err := e.fits(r.Data); err != nil {
			return fmt.Errorf("pawl: %w", err)
		}
		if st.do == "" {
			if err := p.outS.Check(r.Data); err != nil {
				return fmt.Errorf("pawl: the result does not fit: %w", err)
			}
			r.Hide = hide(p.outS, p.opt.private, r.Data, s.secrets)
		} else {
			r.Hide = hide(nil, p.opt.private, r.Data, s.secrets)
		}
	default:
		return errors.New("pawl: the decision is empty: use Again, Use or GiveUp")
	}
	return e.post(ctx, run, r)
}

// Stop ends a run. The context of a running step ends too. With undo, the
// finished steps are undone in the opposite order. A second Stop gets ErrTaken.
func (e *Engine) Stop(ctx context.Context, run, why string, undo bool, by string) error {
	return e.post(ctx, run, Record{Kind: StopAsked, Text: why, Undo: undo, By: by, Once: "stop"})
}

// Repeat starts a new run that takes over everything that was finished in an
// ended run before the step at path was begun for the first time, and goes on
// from there. An empty path repeats all of it. The new run has its own ID, so
// Ctx.Key is different and the steps have their effects once more. What was
// taken over is not undone by the new run.
func (e *Engine) Repeat(ctx context.Context, run, path string, opts ...StartOption) (string, error) {
	o := startOptions{id: rand.Text()}
	for _, f := range opts {
		f(&o)
	}
	if err := checkID(o.id); err != nil {
		return "", err
	}
	old, err := e.j.Get(ctx, run)
	if err != nil {
		return "", err
	}
	if old.Status == Open {
		return "", errors.New("pawl: the run is not over yet, stop it first")
	}
	d := e.find(old)
	if d == nil {
		return "", fmt.Errorf("pawl: there is no code here for version %d of %q", old.Version, old.Workflow)
	}
	recs, err := e.j.Records(ctx, run, 0)
	if err != nil || len(recs) == 0 {
		return "", errors.Join(errors.New("pawl: the run has no records"), err)
	}
	now := e.now()
	out := []Record{{Kind: RunStarted, At: now, Data: recs[0].Data, Hide: recs[0].Hide, By: cutText(o.by, 200), Ref: run, Path: path, Workflow: d.name, Version: d.version}}
	if path != "" {
		found := false
		s := fold(nil)
		for _, r := range recs {
			if found = within(r.Path, path); found {
				break
			}
			s.apply(r)
			r.Copied, r.Used, r.Once, r.Ref = true, nil, "", ""
			switch {
			case r.Kind == StepDone, r.Kind == WaitOver && r.Do != "late", r.Kind == Chosen:
				out = append(out, r)
			case r.Kind == Decided && s.steps[r.Path].kind == StepDone:
				r.Kind, r.Do = StepDone, ""
				out = append(out, r)
			}
		}
		if !found {
			return "", fmt.Errorf("pawl: the step %q was never begun in this run", path)
		}
	}
	return e.create(ctx, Run{ID: o.id, Workflow: d.name, Version: d.version, Shape: d.shape, Status: Open, Created: now, From: run}, out)
}

func within(p, path string) bool {
	rest, ok := strings.CutPrefix(p, path)
	return ok && (rest == "" || strings.ContainsAny(rest[:1], "/[#"))
}

// Get returns the head of a run or ErrNoRun.
func (e *Engine) Get(ctx context.Context, run string) (Run, error) { return e.j.Get(ctx, run) }

// List returns runs, the newest first.
func (e *Engine) List(ctx context.Context, f Filter) ([]Run, error) { return e.j.List(ctx, f) }

// Records returns everything that has happened in a run, in order.
func (e *Engine) Records(ctx context.Context, run string) ([]Record, error) {
	return e.j.Records(ctx, run, 0)
}

// Pending is a place where a run needs somebody.
type Pending struct {
	Run      string
	Path     string
	Question *Question // nil when the outcome of a step is unknown
	Until    *time.Time
	Unknown  string // why the outcome is unknown
	Call     string // the call inside of the step, if it is one
}

// Pending returns the questions and the unknown outcomes of an open run.
func (e *Engine) Pending(ctx context.Context, run string) ([]Pending, error) {
	r, err := e.j.Get(ctx, run)
	if err != nil {
		return nil, err
	}
	out := []Pending{}
	if r.Status != Open {
		return out, nil
	}
	recs, err := e.j.Records(ctx, run, 0)
	if err != nil {
		return nil, err
	}
	s := fold(recs)
	if s.stop != nil || s.failing != nil {
		return out, nil
	}
	for path, st := range s.steps {
		if st.kind == WaitStarted && st.wait.For == "answer" {
			out = append(out, Pending{Run: run, Path: path, Question: st.wait.Question, Until: st.wait.Until})
		}
		if st.kind == StepUnknown {
			out = append(out, Pending{Run: run, Path: path, Unknown: st.text, Call: st.do})
		}
	}
	slices.SortFunc(out, func(a, b Pending) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// Prune removes runs that ended before a time from the journal, except those
// that a connected studio has not received yet.
func (e *Engine) Prune(ctx context.Context, before time.Time) (int, error) {
	return e.j.Prune(ctx, before)
}
