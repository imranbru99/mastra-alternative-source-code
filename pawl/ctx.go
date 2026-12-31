package pawl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Ctx is handed to every step. It is a context.Context that ends when the step
// takes too long, when the run is stopped and when the program closes.
type Ctx struct {
	context.Context
	x    *exec
	path string
	try  int
	call string // the name of a call inside of the step

	mu      sync.Mutex
	used    Usage
	names   map[string]bool
	unknown bool
	wait    time.Duration
	parent  *Ctx
}

// Run returns the ID of the run.
func (c *Ctx) Run() string { return c.x.run.ID }

// Path returns the place of the step in the run, such as "parcels[2]/label".
func (c *Ctx) Path() string { return c.path }

// Try returns 1 on the first try.
func (c *Ctx) Try() int { return c.try }

// Now returns the time by the clock of the engine.
func (c *Ctx) Now() time.Time { return c.x.e.now() }

// Key returns a text that is the same for every try of this step in this run
// and different everywhere else. Send it along to services that recognise a
// repeated request, often in a header called Idempotency-Key.
func (c *Ctx) Key() string {
	h := sha256.Sum256([]byte(c.x.run.ID + "\n" + c.path + "\n" + c.call))
	return hex.EncodeToString(h[:])[:40]
}

// Note writes a line into the journal that people can read in the studio. A
// note is cut after 4,000 bytes, and a run keeps 500 of them.
func (c *Ctx) Note(format string, a ...any) {
	t := cutText(fmt.Sprintf(format, a...), 4000)
	_ = c.x.write(func(s *state) []Record {
		if s.notes >= 500 {
			return nil
		}
		return []Record{{Kind: Note, Path: c.path, Try: c.try, Text: t}}
	})
}

// Spend adds the cost of a model request to the step. The package agent does it by itself.
func (c *Ctx) Spend(u Usage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.used.add(u)
}

// Input returns the input of the run.
func Input[T any](c *Ctx) (T, error) { return read[T](c.x.st.input) }

// Do makes a call inside of a step that is kept by itself. When the step is
// tried again, or the program was restarted, a call that is finished is not made
// again and Do returns what it returned before. The name has to be the same each
// time and different from the other calls in the step.
//
// With the option Once a call whose outcome is unknown is not repeated: Do
// returns ErrUnknown, the step ends, and the run waits for Engine.Resolve.
// Tries and Undo have no meaning here. Timeout works.
func Do[T any](c *Ctx, name string, f func(c *Ctx) (T, error), opts ...Option) (T, error) {
	var none T
	o := options{}
	for _, set := range opts {
		set(&o)
	}
	b, err := c.do(name, o, func(k *Ctx) (json.RawMessage, error) {
		v, err := f(k)
		if err != nil {
			return nil, err
		}
		return write(v)
	})
	if err != nil {
		return none, err
	}
	return read[T](b)
}

func (c *Ctx) do(name string, o options, f func(*Ctx) (json.RawMessage, error)) (json.RawMessage, error) {
	if err := checkName(name); err != nil {
		return nil, Permanent(err)
	}
	if c.call != "" {
		return nil, Permanentf("a call cannot make calls of its own: use the context of the step")
	}
	c.mu.Lock()
	if c.names == nil {
		c.names = map[string]bool{}
	}
	twice, unknown := c.names[name], c.unknown
	c.names[name] = true
	c.mu.Unlock()
	if twice {
		return nil, Permanentf("the call %q is made twice in one step: give each call its own name", name)
	}
	if unknown {
		return nil, ErrUnknown
	}
	c.x.mu.Lock()
	var have callState
	if h := c.x.st.step(c.path).calls[name]; h != nil {
		have = *h
	}
	c.x.mu.Unlock()
	doubt := func(why string) error {
		c.mu.Lock()
		c.unknown = true
		c.mu.Unlock()
		if err := c.x.put(Record{Kind: CallUnknown, Path: c.path, Do: name, Try: c.try, Text: why, Used: c.take()}); err != nil {
			return err
		}
		return ErrUnknown
	}
	switch {
	case have.kind == CallDone:
		return have.out, nil
	case have.kind == CallStarted && o.once:
		return nil, doubt("the program ended while the call was out")
	}
	if err := c.Err(); err != nil {
		return nil, context.Cause(c)
	}
	if o.once {
		if err := c.x.put(Record{Kind: CallStarted, Path: c.path, Do: name, Try: c.try}); err != nil {
			return nil, err
		}
		c.x.e.point("call started")
	}
	k := &Ctx{Context: c.Context, x: c.x, path: c.path, try: c.try, call: name, parent: c}
	if o.timeout > 0 {
		var end context.CancelFunc
		k.Context, end = context.WithTimeout(c.Context, o.timeout)
		defer end()
	}
	out, err := f(k)
	if err == nil {
		err = c.x.e.fits(out)
	}
	if err != nil {
		// what a failed call has cost is counted with the step
		c.Spend(k.used)
		switch {
		case !o.once:
		case classOf(err) != plain:
			if e := c.x.put(Record{Kind: CallReleased, Path: c.path, Do: name, Try: c.try, Text: err.Error()}); e != nil {
				return nil, e
			}
		default:
			return nil, doubt(err.Error())
		}
		return nil, err
	}
	c.x.e.point("call returned")
	return out, c.x.put(Record{Kind: CallDone, Path: c.path, Do: name, Try: c.try, Data: out, Used: k.take(), Final: o.private})
}

// take returns what was spent since it was last asked.
func (c *Ctx) take() *Usage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used == (Usage{}) {
		return nil
	}
	u := c.used
	c.used = Usage{}
	return &u
}

// guard calls a function of the user and turns a panic, and a goroutine that ends itself, into an error.
func guard(f func() (json.RawMessage, error)) (out json.RawMessage, err error) {
	done := make(chan struct{})
	go func() {
		back := false
		defer func() {
			if v := recover(); v != nil {
				out, err = nil, Permanentf("panic: %v", v)
			} else if !back {
				out, err = nil, Permanentf("the goroutine of the step has ended itself with runtime.Goexit")
			}
			close(done)
		}()
		out, err = f()
		back = true
	}()
	<-done
	return out, err
}

func cutText(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + " …"
}

func isEnd(err error) bool {
	return errors.Is(err, errHalt) || errors.Is(err, errClosing) || errors.Is(err, errStop) || errors.Is(err, ErrLeaseLost)
}
