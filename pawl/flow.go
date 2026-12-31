package pawl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

// Flow is a piece of a workflow that takes an I and gives an O. A single step
// is a Flow, and so is everything that is put together from steps. Flows are
// values that never change, so a piece can be used in several workflows.
//
// The zero Flow is not usable. Make one with Step, Ask, Sleep and the other
// functions of this package, and join them with Then:
//
//	order := pawl.Step("check", check).Then(pawl.Step("charge", charge)).Then(pawl.Step("ship", ship))
type Flow[I, O any] struct{ p *part }

// part is a Flow without its types. Values travel as JSON between parts, so
// that a run behaves the same whether a value was just made or read again after
// a restart.
type part struct {
	kind   string // step, seq, all, each, branch, loop, sleep, event, ask
	name   string
	about  string
	kids   []*part
	labels []string // the cases of a branch
	in     reflect.Type
	out    reflect.Type
	opt    options
	limit  int // each: at the same time, loop: rounds
	run    func(x *exec, path string, in json.RawMessage) (json.RawMessage, error)
	undo   func(c *Ctx, in, out json.RawMessage) error
	form   *schema.Schema // the answer to a question
	soft   bool           // there is a value for the case that nothing comes
	err    error
	inS    *schema.Schema
	outS   *schema.Schema
}

type options struct {
	tries   int
	first   time.Duration
	most    time.Duration
	timeout time.Duration
	once    bool
	private bool
	about   string
	within  time.Duration
	undo    any
}

// Option changes how a step works.
type Option func(*options)

// Tries sets how often a step is begun at most, and the pause before the second
// try. Each further pause is twice as long, up to an hour. Without this option a
// step has three tries and a first pause of a second. An error marked with
// Permanent and a panic are never tried again.
func Tries(n int, first time.Duration) Option {
	return func(o *options) { o.tries, o.first = max(1, n), max(0, first) }
}

// Timeout ends the context of a step after d. A step that does not look at its
// context cannot be interrupted.
func Timeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// Once is for steps whose effect must not happen twice and that cannot use Ctx.Key
// to make sure of it. When the program ends during such a step, or the step
// returns an error that is marked neither with Permanent nor with NotDone, its
// outcome is unknown. The run then waits for Engine.Resolve, which means for a
// person, and does not try again by itself.
func Once() Option { return func(o *options) { o.once = true } }

// Private keeps the input and the output of a step out of everything that leaves
// the program. The local journal still has them.
func Private() Option { return func(o *options) { o.private = true } }

// About describes a step for the people who look at the graph.
func About(text string) Option { return func(o *options) { o.about = text } }

// Within limits how long Ask and Event wait. After that the step fails with
// ErrLate as its text, or goes on with the value of Otherwise.
func Within(d time.Duration) Option { return func(o *options) { o.within = d } }

// Undo is called with the input and the output of a finished step when a later
// step fails for good, or when the run is stopped with undoing. The steps are
// undone in the opposite order in which they were finished. The types have to be
// those of the step, which Engine.Add checks.
func Undo[I, O any](f func(c *Ctx, in I, out O) error) Option {
	return func(o *options) { o.undo = f }
}

func newPart[I, O any](kind, name string, opts []Option) *part {
	p := &part{kind: kind, name: name, in: reflect.TypeFor[I](), out: reflect.TypeFor[O](), opt: options{tries: 3, first: time.Second, most: time.Hour}}
	for _, f := range opts {
		f(&p.opt)
	}
	p.about = p.opt.about
	p.err = checkName(name)
	var err error
	if p.inS, err = schema.For(p.in); err != nil {
		p.err = errors.Join(p.err, err)
	}
	if p.outS, err = schema.For(p.out); err != nil {
		p.err = errors.Join(p.err, err)
	}
	if p.opt.undo != nil {
		u, ok := p.opt.undo.(func(*Ctx, I, O) error)
		if !ok {
			p.err = errors.Join(p.err, fmt.Errorf("the types of Undo do not fit: want func(*pawl.Ctx, %v, %v) error, got %T", p.in, p.out, p.opt.undo))
		}
		p.undo = func(c *Ctx, in, out json.RawMessage) error {
			i, err := read[I](in)
			if err != nil {
				return err
			}
			o, err := read[O](out)
			if err != nil {
				return err
			}
			return u(c, i, o)
		}
	}
	return p
}

func checkName(s string) error {
	if s == "" || utf8.RuneCountInString(s) > 60 || strings.TrimSpace(s) != s {
		return fmt.Errorf("the name %q is empty, longer than 60 letters or has spaces around it", s)
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_.", r) {
			return fmt.Errorf("the name %q has a %q in it: use letters, digits, spaces, and - _ .", s, r)
		}
	}
	return nil
}

func read[T any](b json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return v, Permanentf("the journal has a value that does not fit %T: %w", v, err)
	}
	return v, nil
}

func write(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, Permanentf("the value cannot be written as JSON: %w", err)
	}
	return b, nil
}

// Step makes a Flow out of a function. When the function has returned without
// an error, its output is in the journal and it is not called again for this
// place of this run, whatever happens to the program.
//
// If the program ends in the middle of the function, the function is called
// again. Hand Ctx.Key to services that can recognise a repeated request, or use
// the option Once.
func Step[I, O any](name string, f func(c *Ctx, in I) (O, error), opts ...Option) Flow[I, O] {
	p := newPart[I, O]("step", name, opts)
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		return x.step(p, path, in, func(c *Ctx) (json.RawMessage, error) {
			v, err := read[I](in)
			if err != nil {
				return nil, err
			}
			out, err := f(c, v)
			if err != nil {
				return nil, err
			}
			return write(out)
		})
	}
	if f == nil {
		p.err = errors.Join(p.err, errors.New("the function is nil"))
	}
	return Flow[I, O]{p}
}

// Then puts next behind this Flow. The output of the one is the input of the other.
func (f Flow[I, O]) Then[P any](next Flow[O, P]) Flow[I, P] {
	return Flow[I, P]{seq(reflect.TypeFor[I](), reflect.TypeFor[P](), f.p, next.p)}
}

func seq(in, out reflect.Type, ps ...*part) *part {
	p := &part{kind: "seq", in: in, out: out}
	for _, k := range ps {
		if k == nil {
			p.err = errors.New("a Flow is empty: make it with pawl.Step or one of the other functions")
			continue
		}
		if k.kind == "seq" {
			p.kids = append(p.kids, k.kids...)
			p.err = errors.Join(p.err, k.err)
		} else {
			p.kids = append(p.kids, k)
		}
	}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		var err error
		for _, k := range p.kids {
			if in, err = k.run(x, path+k.name, in); err != nil {
				return nil, err
			}
			x.keep(path+k.name, in)
		}
		return in, nil
	}
	return p
}

// inner runs a Flow inside of another one. A sequence has no name of its own.
func (p *part) inner(x *exec, prefix string, in json.RawMessage) (json.RawMessage, error) {
	if p.kind == "seq" {
		return p.run(x, prefix, in)
	}
	out, err := p.run(x, prefix+p.name, in)
	if err == nil {
		x.keep(prefix+p.name, out)
	}
	return out, err
}

// Out returns the output of this step in the current run, for a later step that
// needs more than the output of the step before it. Steps in the same round or
// branch are looked for first. There is an error if the step has not been finished
// in this run, for example because another branch was taken.
func (f Flow[I, O]) Out(c *Ctx) (O, error) {
	var none O
	if f.p == nil || f.p.name == "" {
		return none, Permanentf("only a Flow with a name has an output that can be asked for")
	}
	b, ok := c.x.find(c.path, f.p.name)
	if !ok {
		return none, Permanentf("the step %q has not been finished in this run", f.p.name)
	}
	return read[O](b)
}

// All gives the same input to several flows, runs them at the same time and
// returns their outputs in the order of the flows. When one of them fails for
// good, the others finish the step they are in and begin no new one.
func All[I, O any](name string, flows ...Flow[I, O]) Flow[I, []O] {
	p := newPart[I, []O]("all", name, nil)
	if len(flows) == 0 {
		p.err = errors.Join(p.err, errors.New("there are no flows in it"))
	}
	for _, f := range flows {
		p.kids = append(p.kids, orEmpty(f.p))
	}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		return x.fan(len(p.kids), len(p.kids), func(i int) (json.RawMessage, error) { return p.kids[i].inner(x, path+"/", in) })
	}
	return Flow[I, []O]{p}
}

// Both gives the same input to two flows with different outputs, runs them at
// the same time and joins what they return.
func Both[I, A, B, O any](name string, a Flow[I, A], b Flow[I, B], join func(A, B) O) Flow[I, O] {
	p := newPart[I, O]("all", name, nil)
	p.kids = []*part{orEmpty(a.p), orEmpty(b.p)}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		l, err := x.fan(2, 2, func(i int) (json.RawMessage, error) { return p.kids[i].inner(x, path+"/", in) })
		if err != nil {
			return nil, err
		}
		both, err := read[[2]json.RawMessage](l)
		if err != nil {
			return nil, err
		}
		av, err := read[A](both[0])
		if err != nil {
			return nil, err
		}
		bv, err := read[B](both[1])
		if err != nil {
			return nil, err
		}
		return x.pure(path, func() (json.RawMessage, error) { return write(join(av, bv)) })
	}
	return Flow[I, O]{p}
}

func orEmpty(p *part) *part {
	if p == nil {
		return &part{kind: "seq", err: errors.New("a Flow is empty: make it with pawl.Step or one of the other functions")}
	}
	return p
}

// Each runs a flow for every element of a list, at most atOnce at the same
// time, and returns the outputs in the order of the list. An element whose run
// waits keeps its place among the atOnce.
func Each[I, O any](name string, atOnce int, flow Flow[I, O]) Flow[[]I, []O] {
	p := newPart[[]I, []O]("each", name, nil)
	p.limit, p.kids = max(1, atOnce), []*part{orEmpty(flow.p)}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		l, err := read[[]json.RawMessage](in)
		if err != nil {
			return nil, err
		}
		return x.fan(len(l), p.limit, func(i int) (json.RawMessage, error) {
			return p.kids[0].inner(x, fmt.Sprintf("%s[%d]/", path, i), l[i])
		})
	}
	return Flow[[]I, []O]{p}
}

// Case is one way of a Branch.
type Case[I, O any] struct {
	Label string
	Flow  Flow[I, O]
}

// When names a case of a Branch.
func When[I, O any](label string, flow Flow[I, O]) Case[I, O] { return Case[I, O]{label, flow} }

// Branch asks choose for the label of a case and runs that case only. The choice
// is kept in the journal, so choose is not asked again after a restart.
func Branch[I, O any](name string, choose func(I) string, cases ...Case[I, O]) Flow[I, O] {
	p := newPart[I, O]("branch", name, nil)
	for _, c := range cases {
		p.kids, p.labels = append(p.kids, orEmpty(c.Flow.p)), append(p.labels, c.Label)
		p.err = errors.Join(p.err, checkName(c.Label))
	}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		label, err := x.choose(path, func() (string, error) {
			v, err := read[I](in)
			if err != nil {
				return "", err
			}
			l := choose(v)
			if !slices.Contains(p.labels, l) {
				return "", Permanentf("there is no case %q, only %s", l, strings.Join(p.labels, ", "))
			}
			return l, nil
		})
		if err != nil {
			return nil, err
		}
		i := slices.Index(p.labels, label)
		if i < 0 {
			return nil, x.lost(path, "the journal has the case "+label+", which is no longer there")
		}
		return p.kids[i].inner(x, path+"/"+label+"/", in)
	}
	return Flow[I, O]{p}
}

// Loop runs a flow again and again, each time with the output of the last round,
// as long as again says so. After the given number of rounds the run fails.
func Loop[T any](name string, rounds int, flow Flow[T, T], again func(T) bool) Flow[T, T] {
	p := newPart[T, T]("loop", name, nil)
	p.limit, p.kids = max(1, rounds), []*part{orEmpty(flow.p)}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		for i := 1; ; i++ {
			at := fmt.Sprintf("%s#%d", path, i)
			var err error
			if in, err = p.kids[0].inner(x, at+"/", in); err != nil {
				return nil, err
			}
			more, err := x.choose(at, func() (string, error) {
				v, err := read[T](in)
				if err != nil {
					return "", err
				}
				if !again(v) {
					return "finished", nil
				}
				if i == p.limit {
					return "", Permanentf("the limit of %d rounds is reached", p.limit)
				}
				return "again", nil
			})
			if err != nil {
				return nil, err
			}
			if more != "again" {
				return in, nil
			}
		}
	}
	return Flow[T, T]{p}
}

// Sleep waits and hands its input on. The end of the wait is kept in the
// journal, so it does not matter whether the program runs in the meantime.
func Sleep[T any](name string, d time.Duration, opts ...Option) Flow[T, T] {
	return sleep[T](name, func(T, time.Time) (time.Time, time.Duration) { return time.Time{}, d }, opts)
}

// Until waits for a moment that depends on the input. A moment in the past does not wait.
func Until[T any](name string, when func(T) time.Time, opts ...Option) Flow[T, T] {
	return sleep(name, func(v T, _ time.Time) (time.Time, time.Duration) { return when(v), 0 }, opts)
}

func sleep[T any](name string, when func(T, time.Time) (time.Time, time.Duration), opts []Option) Flow[T, T] {
	p := newPart[T, T]("sleep", name, opts)
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		_, err := x.wait(p, path, func(now time.Time) (*Waiting, error) {
			v, err := read[T](in)
			if err != nil {
				return nil, err
			}
			t, d := when(v, now)
			if d > 0 || t.IsZero() {
				t = now.Add(d)
			}
			return &Waiting{For: "time", Until: &t, Length: d}, nil
		})
		return in, err
	}
	return Flow[T, T]{p}
}

// OnEvent waits for a message with this name and the key that belongs to the
// input, sent with Engine.Send. A message that came before the run got here
// is taken as well. Each message goes to one place of one run.
func OnEvent[I, E any](name, event string, key func(I) string, opts ...Option) Flow[I, E] {
	p := newPart[I, E]("event", name, opts)
	p.err = errors.Join(p.err, checkName(event))
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		return x.wait(p, path, func(time.Time) (*Waiting, error) {
			v, err := read[I](in)
			if err != nil {
				return nil, err
			}
			return &Waiting{For: "event", Event: event, Key: key(v)}, nil
		})
	}
	return Flow[I, E]{p}
}

// Ask puts a question to a person and waits for the answer, for a minute or for
// a month. The form in the studio is made from the type A, which has to be a
// struct. In your own program, answer with Engine.Answer.
func Ask[I, A any](name string, question func(I) Question, opts ...Option) Flow[I, A] {
	p := newPart[I, A]("ask", name, opts)
	if p.form = p.outS; p.form != nil && (p.form.Type != "object" || p.form.Items != nil) {
		p.err = errors.Join(p.err, fmt.Errorf("the answer %v is not a struct", p.out))
	}
	p.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		return x.wait(p, path, func(time.Time) (*Waiting, error) {
			v, err := read[I](in)
			if err != nil {
				return nil, err
			}
			q := question(v)
			if q.Form, err = write(p.form); err != nil {
				return nil, err
			}
			if q.Title == "" {
				q.Title = name
			}
			return &Waiting{For: "answer", Question: &q}, nil
		})
	}
	return Flow[I, A]{p}
}

// Otherwise gives a Flow that waits a value for the case that nothing came
// within the time of Within.
func (f Flow[I, O]) Otherwise(value func(I) O) Flow[I, O] {
	if f.p == nil {
		return f
	}
	q := *f.p
	if q.opt.within <= 0 || q.kind != "event" && q.kind != "ask" {
		q.err = errors.Join(q.err, errors.New("Otherwise belongs to Ask or OnEvent with the option Within"))
	}
	run := q.run
	q.soft = true
	q.run = func(x *exec, path string, in json.RawMessage) (json.RawMessage, error) {
		out, err := run(x, path, in)
		if e, ok := errors.AsType[*StepError](err); ok && e.Path == path && e.Text == ErrLate.Error() {
			return x.pure(path, func() (json.RawMessage, error) {
				v, err := read[I](in)
				if err != nil {
					return nil, err
				}
				return write(value(v))
			})
		}
		return out, err
	}
	return Flow[I, O]{&q}
}

// Workflow is a Flow with a name and a version. Start it with Start.
type Workflow[I, O any] struct{ d *definition }

type definition struct {
	name      string
	version   int
	about     string
	continues []int
	p         *part
	shape     string
	places    map[string]*part // by place, which is a path without numbers
	err       error
}

// Define gives a Flow a name and a version. Raise the version when you change
// the steps: runs that began with the old version go on with the old code, as
// long as you add it to the engine too, or with the new one if you say
// Continues. Errors in the definition are returned by Engine.Add.
func Define[I, O any](name string, version int, about string, flow Flow[I, O]) Workflow[I, O] {
	d := &definition{name: name, version: version, about: about, p: seq(reflect.TypeFor[I](), reflect.TypeFor[O](), flow.p), places: map[string]*part{}}
	d.p.inS, _ = schema.For(d.p.in)
	d.p.outS, _ = schema.For(d.p.out)
	d.err = checkName(name)
	if version < 1 {
		d.err = errors.Join(d.err, errors.New("versions begin with 1"))
	}
	d.scan(d.p, "")
	h := sha256.New()
	shape(h.Write, d.p)
	d.shape = hex.EncodeToString(h.Sum(nil))[:16]
	return Workflow[I, O]{d}
}

func (d *definition) scan(p *part, prefix string) {
	at := prefix
	if p.kind != "seq" {
		at += p.name
		if d.places[at] != nil {
			d.err = errors.Join(d.err, fmt.Errorf("the name %q is there twice", at))
		}
		d.places[at] = p
	}
	if p.err != nil {
		d.err = errors.Join(d.err, fmt.Errorf("%s: %w", at, p.err))
	}
	for i, k := range p.kids {
		next := prefix
		if p.kind != "seq" {
			next = at + "/"
			if p.kind == "branch" {
				next += p.labels[i] + "/"
			}
		}
		d.scan(k, next)
	}
	if p.kind == "branch" {
		for i, l := range p.labels {
			if slices.Index(p.labels, l) != i {
				d.err = errors.Join(d.err, fmt.Errorf("%s: the case %q is there twice", at, l))
			}
		}
	}
}

func shape(w func([]byte) (int, error), p *part) {
	_, _ = w(fmt.Appendf(nil, "(%s %q", p.kind, p.name))
	for i, k := range p.kids {
		if p.kind == "branch" {
			_, _ = w(fmt.Appendf(nil, " %q", p.labels[i]))
		}
		shape(w, k)
	}
	_, _ = w([]byte(")"))
}

// place takes the numbers of elements and rounds out of a path.
func place(path string) string {
	parts := strings.Split(path, "/")
	for i, s := range parts {
		if j := strings.IndexAny(s, "[#"); j >= 0 {
			parts[i] = s[:j]
		}
	}
	return strings.Join(parts, "/")
}

// Continues returns the workflow with the promise that it can also go on with
// runs that began with these versions. Finished steps are recognised by their
// names. Give the current version too if you have changed its steps without
// raising it.
func (w Workflow[I, O]) Continues(versions ...int) Workflow[I, O] {
	d := *w.d
	d.continues = append(slices.Clone(d.continues), versions...)
	return Workflow[I, O]{&d}
}

// Name returns the name of the workflow.
func (w Workflow[I, O]) Name() string { return w.d.name }

func (w Workflow[I, O]) definition() *definition { return w.d }

// Definition is a Workflow of any type.
type Definition interface{ definition() *definition }

// Graph describes a workflow without its code, for the studio and for drawings.
type Graph struct {
	Name      string         `json:"name"`
	Version   int            `json:"version"`
	Shape     string         `json:"shape"`
	About     string         `json:"about,omitempty"`
	Continues []int          `json:"continues,omitempty"`
	Input     *schema.Schema `json:"input"`
	Output    *schema.Schema `json:"output"`
	Parts     []Part         `json:"parts"`
}

// Part is one piece of a Graph.
type Part struct {
	Kind   string        `json:"kind"` // step, all, each, branch, loop, sleep, event or ask
	Name   string        `json:"name"`
	About  string        `json:"about,omitempty"`
	Tries  int           `json:"tries,omitempty"`
	Once   bool          `json:"once,omitempty"`
	Undo   bool          `json:"undo,omitempty"`
	Limit  int           `json:"limit,omitempty"`  // elements at the same time, or rounds
	Within time.Duration `json:"within,omitempty"` // the longest wait
	Ways   []Way         `json:"ways,omitempty"`
}

// Way is one of the flows inside of a Part.
type Way struct {
	Label string `json:"label,omitempty"`
	Parts []Part `json:"parts"`
}

func (d *definition) graph() Graph {
	return Graph{Name: d.name, Version: d.version, Shape: d.shape, About: d.about, Continues: d.continues, Input: d.p.inS, Output: d.p.outS, Parts: draw(d.p)}
}

func draw(p *part) []Part {
	if p.kind == "seq" {
		out := []Part{}
		for _, k := range p.kids {
			out = append(out, draw(k)...)
		}
		return out
	}
	x := Part{Kind: p.kind, Name: p.name, About: p.about, Once: p.opt.once, Undo: p.undo != nil, Limit: p.limit, Within: p.opt.within}
	if p.kind == "step" {
		x.Tries = p.opt.tries
	}
	for i, k := range p.kids {
		w := Way{Parts: draw(k)}
		if p.kind == "branch" {
			w.Label = p.labels[i]
		}
		x.Ways = append(x.Ways, w)
	}
	return []Part{x}
}
