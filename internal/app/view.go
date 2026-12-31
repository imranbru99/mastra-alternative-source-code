package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// span is a stretch of time in which a step did something.
type span struct {
	Kind       string // work, wait, pause, lost, undo or open
	From, To   int64  // milliseconds
	Title      string
	Left, Wide float64 // percent of the track
}

// stepView is a step of a run as people see it.
type stepView struct {
	Path, Place, Name, In, Out, Text string
	Kind                             string // the kind of the part in the graph
	Status                           string
	Tries                            int
	Copied                           bool
	Micros                           int64
	Busy                             int64
	Spans                            []span
	Calls                            []callView
	Notes                            []string
	Lines                            []lineView
	Wait                             *pawl.Waiting
	WaitEnd                          string
	By                               string
	Rounds                           string // where it is: "element 3", "round 2"
}

type callView struct {
	Name, Status, Out string
	Micros            int64
	Model             string
	In, OutTokens     int64
}

// lineView is one line of the story of a step or run.
type lineView struct {
	At         int64
	Path, Text string
	Bad        bool
}

type runView struct {
	Input, Output string
	Steps         []*stepView
	Lines         []lineView
	Gaps          []gapView
	Ticks         []tickView
	Open          bool
}

type gapView struct {
	Left, Wide float64
	Text       string
}

type tickView struct {
	Left float64
	Text string
}

// plain makes a readable text out of JSON, for the search and for comparing.
func plain(b json.RawMessage) string {
	if begin, _, ok := wire.IsCut(b); ok {
		return begin
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return string(b)
	}
	if s, ok := v.(string); ok {
		return s
	}
	var o bytes.Buffer
	e := json.NewEncoder(&o)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if e.Encode(v) != nil {
		return string(b)
	}
	return strings.TrimSpace(o.String())
}

// pretty is plain with a remark when only the beginning was sent.
func pretty(b json.RawMessage) string {
	if len(b) == 0 {
		return ""
	}
	if begin, n, ok := wire.IsCut(b); ok {
		return begin + "\n… (the value has " + size(n) + ", only the beginning is sent to the studio)"
	}
	return plain(b)
}

func size(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d kB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

func (s *service) recordsOf(run int64) ([]pawl.Record, error) {
	rs, err := s.a.DB.All("SELECT body FROM marks WHERE run_id=? ORDER BY n", run)
	if err != nil {
		return nil, err
	}
	out := make([]pawl.Record, 0, len(rs))
	for _, r := range rs {
		var x pawl.Record
		if json.Unmarshal([]byte(r.S("body")), &x) == nil {
			out = append(out, x)
		}
	}
	return out, nil
}

// look folds the records of a run into what is shown. now is used for steps that are still open.
func look(recs []pawl.Record, graph map[string]pawl.Part, now int64, ended bool) runView {
	v := runView{Open: !ended}
	steps := map[string]*stepView{}
	open := map[string]int{} // the span that has not ended yet
	step := func(path string) *stepView {
		s := steps[path]
		if s == nil {
			s = &stepView{Path: path, Place: place(path), Name: last(path), Kind: "step"}
			if i := strings.IndexAny(s.Name, "[#"); i >= 0 {
				s.Name = s.Name[:i]
			}
			if p, ok := graph[s.Place]; ok {
				s.Kind = p.Kind
			}
			s.Rounds = whereabouts(path)
			steps[path] = s
			v.Steps = append(v.Steps, s)
		}
		return s
	}
	end := func(s *stepView, at int64, kind string) {
		if i, ok := open[s.Path]; ok {
			s.Spans[i].To = at
			if s.Spans[i].Kind == "work" && kind != "lost" {
				s.Busy += max(0, at-s.Spans[i].From)
			}
			if kind != "" {
				s.Spans[i].Kind = kind
			}
			delete(open, s.Path)
		}
	}
	begin := func(s *stepView, at int64, kind, title string) {
		end(s, at, "")
		s.Spans = append(s.Spans, span{Kind: kind, From: at, To: at, Title: title})
		open[s.Path] = len(s.Spans) - 1
	}
	stop := int64(0)
	for _, r := range recs {
		at := r.At.UnixMilli()
		stop = max(stop, at)
		say := func(bad bool, f string, a ...any) {
			l := lineView{At: at, Path: r.Path, Text: fmt.Sprintf(f, a...), Bad: bad}
			v.Lines = append(v.Lines, l)
			if r.Path != "" {
				s := step(r.Path)
				s.Lines = append(s.Lines, l)
			}
		}
		by := ""
		if r.By != "" {
			by = " by " + person(r.By)
		}
		if r.Used != nil && r.Path != "" {
			step(r.Path).Micros += r.Used.Micros
		}
		switch r.Kind {
		case pawl.RunStarted:
			v.Input = pretty(r.Data)
			p := r.Path
			r.Path = ""
			switch {
			case r.Ref != "" && p != "":
				say(false, "Started%s as a repetition from “%s” on", by, p)
			case r.Ref != "":
				say(false, "Started%s as a repetition", by)
			default:
				say(false, "Started%s", by)
			}
		case pawl.RunDone:
			v.Output = pretty(r.Data)
			say(false, "Finished")
		case pawl.RunFailing:
			r.Path = ""
			say(true, "Cannot go on. Finished steps with an undo are undone")
		case pawl.RunFailed:
			r.Path = ""
			say(true, "Failed: %s", r.Text)
		case pawl.RunStopped:
			say(true, "Stopped%s", by)
		case pawl.StopAsked:
			how := ""
			if r.Undo {
				how = ", with undoing"
			}
			if r.Text != "" {
				how += ": " + r.Text
			}
			say(true, "Stop asked for%s%s", by, how)
		case pawl.StepStarted:
			s := step(r.Path)
			if i, ok := open[r.Path]; ok && s.Spans[i].Kind == "work" {
				end(s, at, "lost")
				say(true, "The program had ended during try %d", s.Tries)
			}
			s.Tries, s.Status = s.Tries+1, "running"
			if len(r.Data) > 0 {
				s.In = pretty(r.Data)
			}
			begin(s, at, "work", fmt.Sprintf("Try %d", r.Try))
			say(false, "Began, try %d", r.Try)
		case pawl.StepDone:
			s := step(r.Path)
			end(s, at, "")
			s.Status, s.Out, s.Copied, s.Text = "done", pretty(r.Data), r.Copied, ""
			if r.Copied {
				say(false, "Taken over from the earlier run")
			} else {
				say(false, "Finished")
			}
		case pawl.StepFailed:
			s := step(r.Path)
			end(s, at, "fail")
			s.Status, s.Text = "failed", r.Text
			if !r.Final && r.Next != nil {
				s.Status = "retry"
				begin(s, at, "pause", "Pause before the next try")
				say(true, "%s. Next try after %s", r.Text, length(r.Pause.Milliseconds()))
			} else {
				say(true, "Failed for good: %s", r.Text)
			}
		case pawl.StepBroken:
			s := step(r.Path)
			end(s, at, "lost")
			s.Status, s.Tries = "retry", max(0, s.Tries-1)
			say(false, "Interrupted: %s. This does not count as a try", r.Text)
		case pawl.StepUnknown, pawl.CallUnknown:
			s, how := step(r.Path), "fail"
			if died(r) {
				how = "lost"
			}
			end(s, at, how)
			s.Status, s.Text = "unknown", r.Text
			begin(s, at, "wait", "Waits for a decision")
			what := "The outcome"
			if r.Do != "" {
				what = "The outcome of “" + r.Do + "”"
				s.Calls = append(s.Calls, callView{Name: r.Do, Status: "unknown"})
			}
			say(true, "%s is unknown: %s. Nothing is repeated without a decision", what, r.Text)
		case pawl.Decided:
			s := step(r.Path)
			end(s, at, "")
			switch r.Do {
			case "again":
				s.Status = "retry"
				say(false, "Decided%s: it had no effect, do it again", by)
			case "use":
				say(false, "Decided%s: it had worked", by)
				if s.Status = "retry"; r.Ref == "" {
					s.Status, s.Out = "done", pretty(r.Data)
				}
			default:
				s.Status = "failed"
				say(true, "Decided%s: given up. %s", by, r.Text)
			}
		case pawl.WaitStarted:
			s := step(r.Path)
			s.Status, s.Wait = "waiting", r.Wait
			if r.Wait != nil {
				begin(s, at, "wait", waitText(r.Wait))
				if r.Text != "" {
					say(false, "%s", r.Text)
				}
				say(false, "%s", waitText(r.Wait))
			}
		case pawl.WaitOver:
			s := step(r.Path)
			end(s, at, "")
			s.Status, s.Out, s.By, s.Copied = "done", pretty(r.Data), person(r.By), r.Copied
			switch {
			case r.Copied:
				say(false, "Taken over from the earlier run")
			case r.Do == "late":
				s.Status = "late"
				say(true, "Nothing came in time")
			case r.Do == "event":
				say(false, "The event “%s” came", short(r.Ref, 80))
			case r.Do == "answer":
				say(false, "Answered%s", by)
			default:
				say(false, "The time has come")
			}
		case pawl.Chosen:
			s := step(r.Path)
			s.Status, s.Out, s.Copied = "done", pretty(r.Data), r.Copied
			if s.Kind == "loop" {
				say(false, "%s", map[string]string{"again": "Goes round again", "finished": "Is finished with going round"}[s.Out])
			} else {
				say(false, "Took the way “%s”", s.Out)
			}
		case pawl.CallDone:
			s := step(r.Path)
			c := callView{Name: r.Do, Status: "done", Out: pretty(r.Data)}
			if r.Used != nil {
				c.Micros, c.Model, c.In, c.OutTokens = r.Used.Micros, r.Used.Model, r.Used.In, r.Used.Out
			}
			s.Calls = append(s.Calls, c)
			say(false, "Call “%s” finished", r.Do)
		case pawl.CallReleased:
			say(true, "Call “%s” did not happen: %s", r.Do, r.Text)
		case pawl.UndoStarted:
			begin(step(r.Path), at, "undo", "Undoing")
		case pawl.UndoDone:
			s := step(r.Path)
			end(s, at, "")
			s.Status = "undone"
			say(false, "Undone")
		case pawl.UndoFailed:
			s := step(r.Path)
			end(s, at, "fail")
			if r.Final {
				s.Status = "stuck"
				say(true, "Could not be undone: %s", r.Text)
			} else {
				say(true, "Undoing did not work, it is tried again: %s", r.Text)
			}
		case pawl.Note:
			s := step(r.Path)
			s.Notes = append(s.Notes, r.Text)
			say(false, "Note: %s", r.Text)
		}
	}
	if ended {
		now = stop
	}
	for path, i := range open {
		s := steps[path]
		s.Spans[i].To = max(now, s.Spans[i].From)
		if ended {
			s.Status = "dropped"
		}
		if s.Spans[i].Kind == "work" && !ended {
			s.Busy += s.Spans[i].To - s.Spans[i].From
			s.Spans[i].Kind = "open"
		}
	}
	v.spread()
	return v
}

func whereabouts(path string) string {
	out := []string{}
	for _, p := range strings.Split(path, "/") {
		if i := strings.IndexByte(p, '['); i >= 0 {
			var n int
			_, _ = fmt.Sscanf(p[i:], "[%d]", &n)
			out = append(out, fmt.Sprintf("%s %d", p[:i], n+1))
		} else if i := strings.IndexByte(p, '#'); i >= 0 {
			out = append(out, fmt.Sprintf("%s, round %s", p[:i], p[i+1:]))
		}
	}
	return strings.Join(out, ", ")
}

func waitText(w *pawl.Waiting) string {
	until := ""
	if w.Until != nil {
		until = " until " + w.Until.UTC().Format("2 Jan 2006, 15:04:05") + " UTC"
	}
	switch w.For {
	case "event":
		return "Waits for the event “" + w.Event + "” with the key “" + w.Key + "”" + until
	case "answer":
		return "Waits for an answer" + until
	}
	return "Waits" + until
}

// length writes a stretch of time for people.
func length(ms int64) string {
	d := time.Duration(max(0, ms)) * time.Millisecond
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", ms)
	case d < time.Minute:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
}

// spread puts all spans on one line of time. Stretches in which no step was at
// work are pressed together, or a wait of three days would hide everything else.
func (v *runView) spread() {
	type cut struct{ from, to int64 }
	busy, cuts := []cut{}, map[int64]bool{}
	for _, s := range v.Steps {
		for _, x := range s.Spans {
			cuts[x.From], cuts[x.To] = true, true
			if x.Kind != "wait" && x.Kind != "pause" && x.Kind != "lost" {
				busy = append(busy, cut{x.From, x.To})
			}
		}
	}
	if len(cuts) < 2 {
		return
	}
	ts := []int64{}
	for t := range cuts {
		ts = append(ts, t)
	}
	slices.Sort(ts)
	slices.SortFunc(busy, func(a, b cut) int { return int(a.from - b.from) })
	merged := []cut{}
	for _, b := range busy {
		if n := len(merged); n > 0 && b.from <= merged[n-1].to {
			merged[n-1].to = max(merged[n-1].to, b.to)
		} else {
			merged = append(merged, b)
		}
	}
	work := int64(0)
	for _, b := range merged {
		work += b.to - b.from
	}
	atWork := func(a, b int64) bool {
		i, ok := slices.BinarySearchFunc(merged, a, func(c cut, t int64) int {
			switch {
			case c.to <= t:
				return -1
			case c.from > t:
				return 1
			}
			return 0
		})
		_ = i
		return ok
	}
	limit := max(work/5, 400)
	pos, at := map[int64]float64{ts[0]: 0}, 0.0
	for i := 1; i < len(ts); i++ {
		d := ts[i] - ts[i-1]
		w := float64(d)
		if d > limit && !atWork(ts[i-1], ts[i]) {
			w = float64(limit)
			v.Gaps = append(v.Gaps, gapView{Left: at, Wide: w, Text: length(d)})
		}
		at += w
		pos[ts[i]] = at
	}
	if at == 0 {
		at = 1
	}
	for _, s := range v.Steps {
		for i := range s.Spans {
			x := &s.Spans[i]
			x.Left = pos[x.From] / at * 100
			x.Wide = max(0.35, (pos[x.To]-pos[x.From])/at*100)
			if x.Left+x.Wide > 100 {
				x.Left = max(0, 100-x.Wide)
			}
			x.Title += ", " + length(x.To-x.From)
		}
	}
	for i := range v.Gaps {
		v.Gaps[i].Left, v.Gaps[i].Wide = v.Gaps[i].Left/at*100, v.Gaps[i].Wide/at*100
	}
	next, last := 0.0, ""
	for _, t := range ts {
		l, text := pos[t]/at*100, time.UnixMilli(t).UTC().Format("15:04:05")
		covered := slices.ContainsFunc(v.Gaps, func(g gapView) bool { m := g.Left + g.Wide/2; return m > l-4 && m < l+12 })
		if l >= next && l <= 90 && text != last && !covered {
			v.Ticks = append(v.Ticks, tickView{l, text})
			next, last = l+11, text
		}
	}
}

// Style places a span. The numbers are made here, so they are safe.
func (x span) Style() template.CSS { return at(x.Left, x.Wide) }

// Style places a gap.
func (g gapView) Style() template.CSS { return at(g.Left, g.Wide) }

// Style places a tick.
func (t tickView) Style() template.CSS { return template.CSS(fmt.Sprintf("left:%.3f%%", t.Left)) }

func at(l, w float64) template.CSS {
	return template.CSS(fmt.Sprintf("left:%.3f%%;width:%.3f%%", l, w))
}

// parts lists the pieces of a graph by their place.
func parts(g pawl.Graph) map[string]pawl.Part {
	m := map[string]pawl.Part{}
	var add func(ps []pawl.Part, at string)
	add = func(ps []pawl.Part, at string) {
		for _, p := range ps {
			m[at+p.Name] = p
			for _, w := range p.Ways {
				next := at + p.Name + "/"
				if p.Kind == "branch" {
					next += w.Label + "/"
				}
				add(w.Parts, next)
			}
		}
	}
	add(g.Parts, "")
	return m
}

func readGraph(s string) pawl.Graph {
	var g pawl.Graph
	_ = json.Unmarshal([]byte(s), &g)
	return g
}

// tooth is one step in the small picture of a run.
type tooth struct{ Status, Title string }

// teeth is the picture of a run in lists: one tooth for each step.
func (s *service) teeth(runs []Row) error {
	if len(runs) == 0 {
		return nil
	}
	ids, by := []any{}, map[int64]Row{}
	for _, r := range runs {
		ids = append(ids, r.I("id"))
		by[r.I("id")] = r
		r["Teeth"], r["More"] = []tooth{}, 0
	}
	rs, err := s.a.DB.All("SELECT run_id,path,status FROM steps WHERE run_id IN (?"+strings.Repeat(",?", len(ids)-1)+") ORDER BY id", ids...)
	if err != nil {
		return err
	}
	for _, x := range rs {
		r := by[x.I("run_id")]
		l := r["Teeth"].([]tooth)
		if len(l) == 24 {
			r["More"] = r["More"].(int) + 1
			continue
		}
		r["Teeth"] = append(l, tooth{x.S("status"), x.S("path") + ": " + word(x.S("status"))})
	}
	return nil
}

// counted is the word behind a number of runs.
var counted = map[string]string{"running": "at work", "question": "waiting for an answer", "unknown": "with an unknown outcome", "event": "waiting for an event", "waiting": "waiting for a time", "retry": "in a pause before a try"}

var words = map[string]string{"open": "open", "running": "at work", "done": "finished", "failed": "failed", "stopped": "stopped", "question": "waits for an answer", "unknown": "outcome unknown", "event": "waits for an event", "waiting": "waits for a time", "retry": "pause before the next try", "late": "nobody came in time", "undone": "undone", "stuck": "could not be undone", "dropped": "not finished"}

func word(s string) string {
	if w := words[s]; w != "" {
		return w
	}
	return s
}

// dollars writes millionths of a dollar.
func dollars(m int64) string {
	switch {
	case m == 0:
		return "–"
	case m < 10_000:
		return fmt.Sprintf("$%.4f", float64(m)/1e6)
	}
	return fmt.Sprintf("$%.2f", float64(m)/1e6)
}

// BusyText is the time of work.
func (s *stepView) BusyText() string { return length(s.Busy) }

// Cost is what the model has cost in this step.
func (s *stepView) Cost() string { return dollars(s.Micros) }

// Word says how the step is.
func (s *stepView) Word() string { return word(s.Status) }

// Cost is what this request has cost.
func (c callView) Cost() string { return dollars(c.Micros) }

// Clock is the time of day in UTC.
func (l lineView) Clock() string { return time.UnixMilli(l.At).UTC().Format("2 Jan 15:04:05.0") }
