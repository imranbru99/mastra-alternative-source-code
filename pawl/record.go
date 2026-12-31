package pawl

import (
	"encoding/json"
	"time"
)

// Kind says what a Record is about.
type Kind string

// The kinds of records. A journal is a list of these, and the state of a run
// is what you get when you read them in order.
const (
	RunStarted   Kind = "run.started"   // Data is the input
	RunFailing   Kind = "run.failing"   // a step has failed for good, undoing begins
	RunDone      Kind = "run.done"      // Data is the result
	RunFailed    Kind = "run.failed"    //
	RunStopped   Kind = "run.stopped"   //
	StopAsked    Kind = "stop.asked"    // By and Note say who and why, Undo whether finished steps are undone
	StepStarted  Kind = "step.started"  // Data is the input, on the first try
	StepDone     Kind = "step.done"     // Data is the output
	StepFailed   Kind = "step.failed"   // Final, or Next is the time of the next try
	StepBroken   Kind = "step.broken"   // the program was closed during the step, the try does not count
	StepUnknown  Kind = "step.unknown"  // a step with Once has begun and its outcome is not known
	Decided      Kind = "decided"       // a person has settled an unknown outcome, Do says how
	WaitStarted  Kind = "wait.started"  // Wait says for what
	WaitOver     Kind = "wait.over"     // Do is time, event, answer or late
	Chosen       Kind = "chosen"        // the case of a branch, or whether a loop goes round again
	CallStarted  Kind = "call.started"  // a call with Once inside of a step
	CallDone     Kind = "call.done"     //
	CallUnknown  Kind = "call.unknown"  //
	CallReleased Kind = "call.released" // it is certain that the call had no effect, so it may be made again
	UndoStarted  Kind = "undo.started"  //
	UndoDone     Kind = "undo.done"     //
	UndoFailed   Kind = "undo.failed"   //
	Note         Kind = "note"          // written with Ctx.Note
)

// Record is one line of the journal. Records are only added, never changed.
type Record struct {
	Seq  int64     `json:"seq"`            // place in the whole journal, given by the journal
	Run  string    `json:"run"`            //
	N    int       `json:"n"`              // place in the run, given by the journal
	Kind Kind      `json:"kind"`           //
	Path string    `json:"path,omitempty"` // place in the workflow, such as "parcels[2]/label"
	At   time.Time `json:"at"`

	Try    int             `json:"try,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Hide   []string        `json:"hide,omitempty"` // JSON pointers into Data that never leave this machine
	Text   string          `json:"text,omitempty"` // an error, a note or a reason
	By     string          `json:"by,omitempty"`   // the person or program behind it
	Do     string          `json:"do,omitempty"`   // see the kinds
	Next   *time.Time      `json:"next,omitempty"`
	Pause  time.Duration   `json:"pause,omitempty"`
	Final  bool            `json:"final,omitempty"`
	Undo   bool            `json:"undo,omitempty"`
	Copied bool            `json:"copied,omitempty"` // taken over from another run by Repeat
	Ref    string          `json:"ref,omitempty"`    // the event or the run that this belongs to
	Wait   *Waiting        `json:"wait,omitempty"`
	Used   *Usage          `json:"used,omitempty"`

	Workflow string `json:"workflow,omitempty"` // with RunStarted
	Version  int    `json:"version,omitempty"`

	// Once is unique in its run. The journal refuses a second record with the same text with ErrTaken.
	Once string `json:"once,omitempty"`
}

// Waiting describes what a run waits for.
type Waiting struct {
	For      string        `json:"for"`             // time, event or answer
	Set      time.Time     `json:"set"`             // when the wait began
	Until    *time.Time    `json:"until,omitempty"` // the end of the wait, or the last moment for an event or an answer
	Length   time.Duration `json:"length,omitempty"`
	Event    string        `json:"event,omitempty"`
	Key      string        `json:"key,omitempty"`
	Secret   bool          `json:"secret,omitempty"` // the key has a secret in it
	Question *Question     `json:"question,omitempty"`
}

// Question is put to a person.
type Question struct {
	Title   string          `json:"title"`
	Text    string          `json:"text,omitempty"`
	Manager bool            `json:"manager,omitempty"` // only a manager may answer in the studio
	Form    json.RawMessage `json:"form,omitempty"`    // the schema of the answer, filled in by the library
}

// Usage is what a model request has cost.
type Usage struct {
	Model    string `json:"model,omitempty"`
	In       int64  `json:"in,omitempty"`     // tokens
	Out      int64  `json:"out,omitempty"`    // tokens
	Micros   int64  `json:"micros,omitempty"` // millionths of a dollar
	Requests int    `json:"requests,omitempty"`
}

func (u *Usage) add(o Usage) {
	if o.Model != "" {
		u.Model = o.Model
	}
	u.In, u.Out, u.Micros, u.Requests = u.In+o.In, u.Out+o.Out, u.Micros+o.Micros, u.Requests+o.Requests
}

// Status is the state of a run.
type Status string

// The states of a run. A run that waits, for whatever, is Open.
const (
	Open    Status = "open"
	Done    Status = "done"
	Failed  Status = "failed"
	Stopped Status = "stopped"
)

// Run is the head of a run.
type Run struct {
	ID       string    `json:"id"`
	Workflow string    `json:"workflow"`
	Version  int       `json:"version"`
	Shape    string    `json:"shape"` // fingerprint of the steps the run began with
	Status   Status    `json:"status"`
	Created  time.Time `json:"created"`
	Ended    time.Time `json:"ended,omitzero"`
	From     string    `json:"from,omitempty"` // the run that this one repeats
}

// Advance changes the head of a run as a record demands. It is meant for authors of journals.
func (r *Run) Advance(rec Record) {
	switch rec.Kind {
	case RunDone:
		r.Status, r.Ended = Done, rec.At
	case RunFailed:
		r.Status, r.Ended = Failed, rec.At
	case RunStopped:
		r.Status, r.Ended = Stopped, rec.At
	}
}
