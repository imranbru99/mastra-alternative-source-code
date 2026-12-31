package pawl

import (
	"context"
	"encoding/json"
	"time"
)

// Journal keeps runs and their records. This module brings three of them:
// Memory for tests, File for one process without a database, and the package
// sqlite for several processes on one machine. The package journaltest checks
// an own one.
//
// Every method is atomic: after a crash it has happened completely or not at all,
// and when it returns without an error, its effect survives a loss of power.
type Journal interface {
	// ID is a random name that a journal gets when it is created and keeps for good.
	ID() string
	// Create adds a run with its first records. If the run exists, it returns the existing one and false.
	Create(ctx context.Context, r Run, recs []Record) (Run, bool, error)
	// Get returns the head of a run or ErrNoRun.
	Get(ctx context.Context, id string) (Run, error)
	// List returns runs, the newest first.
	List(ctx context.Context, f Filter) ([]Run, error)
	// Records returns the records of a run with N greater than after.
	Records(ctx context.Context, run string, after int) ([]Record, error)
	// Since returns records of all runs in the order in which they were written, with Seq greater than after.
	Since(ctx context.Context, after int64, max int) ([]Record, error)

	// Claim hands a run that is due to a worker. No other worker gets it until it is released or the worker is silent for too long.
	Claim(ctx context.Context, w Worker) (Lease, bool, error)
	// Renew shows that the worker is alive. It returns how often the run was poked, or ErrLeaseLost.
	Renew(ctx context.Context, l Lease) (int64, error)
	// Release gives a run back. It becomes due at the time in r, or at once when it was poked since r.Pokes.
	Release(ctx context.Context, l Lease, r Rest) error
	// Append adds records to a run. It returns ErrLeaseLost, or ErrTaken when a record's Once exists.
	Append(ctx context.Context, l Lease, recs ...Record) error

	// Post adds a record to an open run without a lease, and pokes the run.
	Post(ctx context.Context, run string, rec Record) error
	// Send stores an event and pokes the runs that wait for it. It returns false when an event with this ID exists.
	Send(ctx context.Context, ev Event) (bool, error)
	// Take gives the oldest event that nobody has taken to a run, and adds the record that rec makes of it.
	Take(ctx context.Context, l Lease, name, key string, rec func(Event) Record) (bool, error)

	// Mark notes how far a reader of Since has come. Prune keeps what a marked reader has not seen.
	Mark(ctx context.Context, reader string, seq int64) error
	// Marked returns what was marked, or 0.
	Marked(ctx context.Context, reader string) (int64, error)
	// Prune removes runs that ended before a time and returns their number.
	Prune(ctx context.Context, before time.Time) (int, error)
	Close() error
}

// Event is a message to whichever run waits for its name and key.
type Event struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Key  string          `json:"key"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

// Code names a workflow that a process can run. An empty Shape fits every shape.
type Code struct {
	Workflow string
	Version  int
	Shape    string
}

// Fits reports whether a run can go on with this code.
func (c Code) Fits(r Run) bool {
	return c.Workflow == r.Workflow && c.Version == r.Version && (c.Shape == "" || c.Shape == r.Shape)
}

// Worker is a process that asks for work.
type Worker struct {
	ID     string
	Now    time.Time     // the time by the worker's clock
	Codes  []Code        // what it can run
	Silent time.Duration // after this time without Renew a run may be taken over
}

// Lease is the right to continue a run.
type Lease struct {
	Run    Run
	Worker string
	Turn   int64 // grows with each claim, so that a late worker is recognised
	Pokes  int64
}

// Rest says until when a run rests.
type Rest struct {
	Now   time.Time
	Until time.Time // zero: until it is poked
	Pokes int64     // the number of pokes that the worker has seen
}

// Filter chooses runs.
type Filter struct {
	Workflow string
	Status   Status
	Limit    int // 0 means 100
}
