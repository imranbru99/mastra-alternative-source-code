package pawl

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

// Memory returns a journal that is gone when the program ends. It is meant for tests.
func Memory() Journal { return newMemory(rand.Text()) }

type memRun struct {
	head   Run
	recs   []Record
	once   map[string]bool
	owner  string
	beat   time.Time // monotonic, so that a changed clock does not matter
	turn   int64
	pokes  int64
	due    time.Time
	never  bool // rests until it is poked
	rested time.Time
	waits  map[string][2]string // path -> event name and key
}

type memEvent struct {
	Event
	taken string
}

// memory holds everything in maps. With log set, each change is written there before it is made.
type memory struct {
	mu     sync.Mutex
	id     string
	seq    int64
	runs   map[string]*memRun
	order  []string
	all    []Record
	events map[string]*memEvent
	queue  []string
	marks  map[string]int64
	log    func(entry) error
	shrink func() error
	closed bool
}

// entry is one change, and one line of a File journal.
type entry struct {
	ID     string           `json:"id,omitempty"`
	Seq    int64            `json:"seq,omitempty"`
	Create *Run             `json:"create,omitempty"`
	Recs   []Record         `json:"recs,omitempty"`
	Event  *Event           `json:"event,omitempty"`
	Taken  string           `json:"taken,omitempty"` // the run that took Event
	Take   string           `json:"take,omitempty"`  // the ID of an event taken by Recs[0].Run
	Marks  map[string]int64 `json:"marks,omitempty"`
}

func newMemory(id string) *memory {
	return &memory{id: id, runs: map[string]*memRun{}, events: map[string]*memEvent{}, marks: map[string]int64{}}
}

var errClosed = errors.New("pawl: the journal is closed")

func (m *memory) ID() string { return m.id }

// write makes a change durable, then real.
func (m *memory) write(e entry) error {
	if m.closed {
		return errClosed
	}
	if m.log != nil {
		if err := m.log(e); err != nil {
			return err
		}
	}
	m.apply(e)
	return nil
}

func (m *memory) apply(e entry) {
	if e.ID != "" {
		m.id = e.ID
	}
	m.seq = max(m.seq, e.Seq)
	if e.Create != nil {
		m.runs[e.Create.ID] = &memRun{head: *e.Create, once: map[string]bool{}, waits: map[string][2]string{}}
		m.order = append(m.order, e.Create.ID)
	}
	if e.Event != nil {
		m.events[e.Event.ID] = &memEvent{Event: *e.Event, taken: e.Taken}
		m.queue = append(m.queue, e.Event.ID)
	}
	for _, r := range e.Recs {
		m.seq = max(m.seq, r.Seq)
		m.all = append(m.all, r)
		run := m.runs[r.Run]
		run.recs = append(run.recs, r)
		if r.Once != "" {
			run.once[r.Once] = true
		}
		if r.Kind == WaitStarted && r.Wait != nil && r.Wait.For == "event" {
			run.waits[r.Path] = [2]string{r.Wait.Event, r.Wait.Key}
		}
		if r.Kind == WaitOver {
			delete(run.waits, r.Path)
		}
		run.head.Advance(r)
	}
	if e.Take != "" {
		m.events[e.Take].taken = e.Recs[0].Run
	}
	for k, v := range e.Marks {
		m.marks[k] = v
	}
}

// number gives records their places and refuses a Once that exists.
func (m *memory) number(run *memRun, id string, n int, recs []Record) ([]Record, error) {
	out, seen := slices.Clone(recs), map[string]bool{}
	for i := range out {
		if o := out[i].Once; o != "" {
			if seen[o] || run != nil && run.once[o] {
				return nil, ErrTaken
			}
			seen[o] = true
		}
		out[i].Run, out[i].N, out[i].Seq = id, n+i+1, m.seq+int64(i)+1
	}
	return out, nil
}

func (m *memory) Create(_ context.Context, r Run, recs []Record) (Run, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if have := m.runs[r.ID]; have != nil {
		return have.head, false, nil
	}
	recs, err := m.number(nil, r.ID, 0, recs)
	if err != nil {
		return Run{}, false, err
	}
	return r, true, m.write(entry{Create: &r, Recs: recs})
}

func (m *memory) Get(_ context.Context, id string) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[id]; r != nil {
		return r.head, nil
	}
	return Run{}, ErrNoRun
}

func (m *memory) List(_ context.Context, f Filter) ([]Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Limit <= 0 {
		f.Limit = 100
	}
	out := []Run{}
	for _, id := range slices.Backward(m.order) {
		r := m.runs[id].head
		if (f.Workflow == "" || r.Workflow == f.Workflow) && (f.Status == "" || r.Status == f.Status) {
			if out = append(out, r); len(out) == f.Limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memory) Records(_ context.Context, run string, after int) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[run]
	if r == nil {
		return nil, ErrNoRun
	}
	return slices.Clone(r.recs[min(max(after, 0), len(r.recs)):]), nil
}

func (m *memory) Since(_ context.Context, after int64, n int) ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, _ := slices.BinarySearchFunc(m.all, after+1, func(r Record, s int64) int { return int(r.Seq - s) })
	return slices.Clone(m.all[i:min(len(m.all), i+n)]), nil
}

func (m *memory) Claim(_ context.Context, w Worker) (Lease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Lease{}, false, errClosed
	}
	var best *memRun
	for _, id := range m.order {
		r := m.runs[id]
		if r.head.Status != Open || r.owner != "" && time.Since(r.beat) < w.Silent {
			continue
		}
		// a clock that was set back would make a run sleep too long, so it is looked at again
		if r.owner == "" && (r.never || r.due.After(w.Now)) && !w.Now.Before(r.rested.Add(-2*time.Second)) {
			continue
		}
		if (best == nil || r.due.Before(best.due)) && slices.ContainsFunc(w.Codes, func(c Code) bool { return c.Fits(r.head) }) {
			best = r
		}
	}
	if best == nil {
		return Lease{}, false, nil
	}
	best.owner, best.beat = w.ID, time.Now()
	best.turn++
	return Lease{Run: best.head, Worker: w.ID, Turn: best.turn, Pokes: best.pokes}, true, nil
}

func (m *memory) leased(l Lease) (*memRun, error) {
	r := m.runs[l.Run.ID]
	if m.closed {
		return nil, errClosed
	}
	if r == nil || r.owner != l.Worker || r.turn != l.Turn {
		return nil, ErrLeaseLost
	}
	return r, nil
}

func (m *memory) Renew(_ context.Context, l Lease) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.leased(l)
	if err != nil {
		return 0, err
	}
	r.beat = time.Now()
	return r.pokes, nil
}

func (m *memory) Release(_ context.Context, l Lease, rest Rest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.leased(l)
	if err != nil {
		return err
	}
	r.owner, r.due, r.never, r.rested = "", rest.Until, rest.Until.IsZero(), rest.Now
	if r.pokes != rest.Pokes {
		r.due, r.never = rest.Now, false
	}
	return nil
}

func (m *memory) Append(_ context.Context, l Lease, recs ...Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.leased(l)
	if err != nil {
		return err
	}
	if recs, err = m.number(r, l.Run.ID, len(r.recs), recs); err != nil {
		return err
	}
	return m.write(entry{Recs: recs})
}

func (r *memRun) poke() {
	r.pokes++
	r.due, r.never = time.Time{}, false
}

func (m *memory) Post(_ context.Context, id string, rec Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[id]
	if r == nil {
		return ErrNoRun
	}
	if r.head.Status != Open {
		return ErrEnded
	}
	recs, err := m.number(r, id, len(r.recs), []Record{rec})
	if err != nil {
		return err
	}
	if err := m.write(entry{Recs: recs}); err != nil {
		return err
	}
	r.poke()
	return nil
}

func (m *memory) Send(_ context.Context, ev Event) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.events[ev.ID] != nil {
		return false, nil
	}
	if err := m.write(entry{Event: &ev}); err != nil {
		return false, err
	}
	for _, r := range m.runs {
		for _, w := range r.waits {
			if w == [2]string{ev.Name, ev.Key} && r.head.Status == Open {
				r.poke()
				break
			}
		}
	}
	return true, nil
}

func (m *memory) Take(_ context.Context, l Lease, name, key string, rec func(Event) Record) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.leased(l)
	if err != nil {
		return false, err
	}
	for _, id := range m.queue {
		ev := m.events[id]
		if ev.taken != "" || ev.Name != name || ev.Key != key {
			continue
		}
		recs, err := m.number(r, l.Run.ID, len(r.recs), []Record{rec(ev.Event)})
		if err != nil {
			return false, err
		}
		return true, m.write(entry{Recs: recs, Take: id})
	}
	return false, nil
}

func (m *memory) Mark(_ context.Context, reader string, seq int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.write(entry{Marks: map[string]int64{reader: seq}})
}

func (m *memory) Marked(_ context.Context, reader string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.marks[reader], nil
}

func (m *memory) Prune(_ context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, errClosed
	}
	seen := int64(1<<63 - 1)
	for _, v := range m.marks {
		seen = min(seen, v)
	}
	gone := map[string]bool{}
	for id, r := range m.runs {
		if r.head.Status != Open && r.head.Ended.Before(before) && r.recs[len(r.recs)-1].Seq <= seen {
			gone[id] = true
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	for id := range gone {
		delete(m.runs, id)
	}
	for id, ev := range m.events {
		if gone[ev.taken] {
			// the ID is kept, so that a late copy of the event is still recognised
			ev.Data = json.RawMessage("null")
			m.events[id] = ev
		}
	}
	m.order = slices.DeleteFunc(m.order, func(id string) bool { return gone[id] })
	m.all = slices.DeleteFunc(m.all, func(r Record) bool { return gone[r.Run] })
	if m.shrink != nil {
		return len(gone), m.shrink()
	}
	return len(gone), nil
}

func (m *memory) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}
