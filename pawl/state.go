package pawl

import (
	"encoding/json"
	"time"
)

// state is what the records of a run add up to.
type state struct {
	n       int // the last record that is in here
	input   json.RawMessage
	status  Status
	output  json.RawMessage
	error   string
	from    string
	fromAt  string
	steps   map[string]*stepState
	order   []string // finished steps, in this order
	stop    *Record
	failing *Record
	undone  map[string]*stepState
	secrets map[string]bool
	notes   int
	used    Usage
}

type stepState struct {
	kind    Kind // the last record that changed the step
	tries   int
	crashes int // in a row
	fails   int
	next    time.Time
	pause   time.Duration
	at      time.Time
	in, out json.RawMessage
	text    string
	wait    *Waiting
	do      string
	copied  bool
	calls   map[string]*callState
}

type callState struct {
	kind Kind
	try  int
	out  json.RawMessage
}

func fold(recs []Record) *state {
	s := &state{steps: map[string]*stepState{}, undone: map[string]*stepState{}, secrets: map[string]bool{}, status: Open}
	for _, r := range recs {
		s.apply(r)
	}
	return s
}

func (s *state) step(path string) *stepState {
	if s.steps[path] == nil {
		s.steps[path] = &stepState{calls: map[string]*callState{}}
	}
	return s.steps[path]
}

func (s *state) apply(r Record) {
	s.n = r.N
	secretsIn(r.Data, r.Hide, s.secrets)
	if r.Used != nil {
		s.used.add(*r.Used)
	}
	switch r.Kind {
	case RunStarted:
		s.input, s.from, s.fromAt = r.Data, r.Ref, r.Path
	case RunDone:
		s.status, s.output = Done, r.Data
	case RunFailed:
		s.status, s.error = Failed, r.Text
	case RunStopped:
		s.status, s.error = Stopped, r.Text
	case RunFailing:
		s.failing = &r
	case StopAsked:
		s.stop = &r
	case Note:
		s.notes++
	case CallStarted, CallDone, CallUnknown, CallReleased:
		st := s.step(r.Path)
		st.calls[r.Do] = &callState{kind: r.Kind, try: r.Try, out: r.Data}
		if r.Kind == CallUnknown {
			st.kind, st.text = StepUnknown, r.Text
			st.do = r.Do
		}
	case UndoStarted, UndoDone, UndoFailed:
		u := s.undone[r.Path]
		if u == nil {
			u = &stepState{}
			s.undone[r.Path] = u
		}
		u.set(r)
	case Decided:
		st := s.step(r.Path)
		c := st.calls[st.do]
		if st.do == "" {
			c = nil
		}
		st.kind, st.next, st.pause, st.do, st.at = StepFailed, time.Time{}, 0, "", r.At
		switch {
		case r.Do == "fail":
			st.do, st.text = "final", r.Text
		case r.Do == "use" && c != nil: // the outcome of a call inside of the step
			c.kind, c.out = CallDone, r.Data
		case r.Do == "use":
			st.kind, st.out = StepDone, r.Data
			s.order = append(s.order, r.Path)
		case c != nil:
			c.kind = CallReleased
		}
	case StepStarted, StepDone, StepFailed, StepBroken, StepUnknown, WaitStarted, WaitOver, Chosen:
		st := s.step(r.Path)
		st.set(r)
		if r.Kind == StepDone || r.Kind == WaitOver && r.Do != "late" {
			st.copied = r.Copied
			s.order = append(s.order, r.Path)
		}
	}
}

func (st *stepState) set(r Record) {
	switch r.Kind {
	case StepStarted, UndoStarted:
		if st.kind == r.Kind { // the program ended in the middle of the last try
			st.crashes++
		}
		st.tries = r.Try
		if r.Data != nil {
			st.in = r.Data
		}
	case StepBroken:
		st.tries--
	case StepFailed, UndoFailed:
		st.text, st.crashes, st.fails = r.Text, 0, st.fails+1
		if r.Next != nil {
			st.next, st.pause = *r.Next, r.Pause
		} else {
			st.next = time.Time{}
		}
	case StepDone, WaitOver, Chosen, UndoDone:
		st.out, st.text = r.Data, r.Text
	case StepUnknown:
		st.text, st.do = r.Text, ""
	case WaitStarted:
		st.wait = r.Wait
	}
	st.kind, st.at = r.Kind, r.At
	if r.Kind == StepFailed || r.Kind == UndoFailed || r.Kind == WaitOver {
		st.do = r.Do
	}
	if r.Final {
		st.do = "final"
	}
}
