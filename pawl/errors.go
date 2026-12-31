package pawl

import (
	"errors"
	"fmt"
	"time"
)

// Errors that callers can test for with errors.Is.
var (
	// ErrNoRun says that the journal has no run with this name.
	ErrNoRun = errors.New("pawl: no such run")
	// ErrEnded says that the run is over and takes nothing more.
	ErrEnded = errors.New("pawl: the run is over")
	// ErrTaken says that somebody else was first: the question is answered, the stop is asked for, the decision is made.
	ErrTaken = errors.New("pawl: this was already settled")
	// ErrNotWaiting says that nothing waits at this place of the run.
	ErrNotWaiting = errors.New("pawl: nothing waits there")
	// ErrLeaseLost says that another process has taken over the run.
	ErrLeaseLost = errors.New("pawl: the run belongs to another process now")
	// ErrLate is the cause of a failure when nobody answered, or no event came, within the time.
	ErrLate = errors.New("nothing came in time")
	// ErrStopped is returned by Wait for a run that a person or a program has stopped.
	ErrStopped = errors.New("pawl: the run was stopped")
	// ErrFailed is returned by Wait for a run that has failed.
	ErrFailed = errors.New("pawl: the run has failed")
	// ErrUnknown says that a call with Once has begun and nobody knows whether it had an effect.
	ErrUnknown = errors.New("the outcome is unknown")
	// ErrInUse says that another process has opened a journal that only one process may use.
	ErrInUse = errors.New("pawl: another process uses this journal")
)

type class int

const (
	plain     class = iota
	permanent       // trying again cannot help
	notDone         // it is certain that nothing has happened
)

type classed struct {
	err   error
	class class
	after time.Duration
}

func (e *classed) Error() string { return e.err.Error() }
func (e *classed) Unwrap() error { return e.err }

// Permanent marks an error that must not be tried again, such as a refused card.
// A nil error stays nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &classed{err: err, class: permanent}
}

// Permanentf is Permanent with a text.
func Permanentf(format string, a ...any) error { return Permanent(fmt.Errorf(format, a...)) }

// NotDone marks an error of which it is certain that nothing has happened yet,
// such as a connection that was refused. Only such an error lets a step with
// Once be tried again without asking a person. A nil error stays nil.
func NotDone(err error) error {
	if err == nil {
		return nil
	}
	return &classed{err: err, class: notDone}
}

// RetryAfter is NotDone with the earliest moment for the next try, for services
// that say how long they want to be left alone. A nil error stays nil.
func RetryAfter(err error, d time.Duration) error {
	if err == nil {
		return nil
	}
	return &classed{err: err, class: notDone, after: d}
}

// IsPermanent reports whether an error was marked with Permanent.
func IsPermanent(err error) bool { return classOf(err) == permanent }

// IsNotDone reports whether an error was marked with NotDone or RetryAfter.
func IsNotDone(err error) bool { return classOf(err) == notDone }

func classOf(err error) class {
	if c, ok := errors.AsType[*classed](err); ok {
		return c.class
	}
	return plain
}

// StepError is the failure of a step, as it stands in the journal.
type StepError struct {
	Path string // the place in the run, such as "charge" or "parcels[2]/label"
	Text string
}

func (e *StepError) Error() string { return e.Path + ": " + e.Text }

// The reasons for which the engine leaves a run before it is over. They never reach a step's caller.
var (
	errStop    = errors.New("the run was stopped")
	errClosing = errors.New("the program is closing")
	errHalt    = errors.New("the run cannot go on in this process")
	errSibling = errors.New("another branch has failed")
)

type rest struct{ wake time.Time }

func (*rest) Error() string { return "the run waits" }
