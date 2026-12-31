package app

import (
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

var errCursor = errors.New("cursor")

// take stores a delivery. The number of the last record in the journal decides
// what is new, so a delivery that comes twice, late or in the wrong order
// changes nothing.
func (s *service) take(p, j Row, b wire.Batch) (wire.Back, []int64) {
	ws := p.I("workspace_id")
	last, fresh := b.After, int64(0)
	for _, r := range b.Records {
		if r.Seq <= last || r.Run == "" || len(r.Run) > 200 || len(r.Path) > 2000 || r.N < 1 || r.At.IsZero() || r.At.Year() < 1970 || r.At.Year() > 9999 {
			return no(wire.CodeForm, "the records are not in order"), nil
		}
		if last = r.Seq; r.Kind == pawl.RunStarted && r.N == 1 {
			fresh++
		}
	}
	where := s.a.DB.Int("SELECT cursor FROM journals WHERE id=?", j.I("id"))
	if where != b.After {
		back := no(wire.CodeCursor, "these records do not follow on what the studio has")
		back.Cursor = where
		return back, nil
	}
	if len(b.Records) == 0 {
		return wire.Back{Cursor: where}, nil
	}
	if fresh > 0 {
		if err := s.a.Spend(ws, "runs", fresh); err != nil {
			text := "the plan is used up"
			if asUser(err) {
				text = err.Error()
			}
			_, _ = s.a.DB.Run("UPDATE programs SET held=? WHERE id=?", text, p.I("id"))
			return no(wire.CodeQuota, text), nil
		}
	}
	runs := map[int64]bool{}
	err := s.tx(func(t tx) error {
		n, err := t.Run("UPDATE journals SET cursor=? WHERE id=? AND cursor=?", last, j.I("id"), b.After)
		if err != nil {
			return err
		}
		if n == 0 {
			return errCursor
		}
		for _, r := range b.Records {
			id, err := s.put(t, p, j, r)
			if err != nil {
				return err
			}
			if id > 0 {
				runs[id] = true
			}
		}
		for id := range runs {
			if err := settle(t, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if fresh > 0 {
			s.a.Meter(ws, "runs", -fresh)
		}
		if errors.Is(err, errCursor) {
			back := no(wire.CodeCursor, "another delivery was faster")
			back.Cursor = s.a.DB.Int("SELECT cursor FROM journals WHERE id=?", j.I("id"))
			return back, nil
		}
		slog.Error("records", "err", err)
		return no(wire.CodeBusy, "the studio cannot write at the moment"), nil
	}
	if p.S("held") != "" {
		_, _ = s.a.DB.Run("UPDATE programs SET held='' WHERE id=?", p.I("id"))
	}
	ids := []int64{}
	for id := range runs {
		ids = append(ids, id)
		s.judge(id)
	}
	return wire.Back{Cursor: last}, ids
}

// place takes the numbers of elements and rounds out of a path.
func place(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if j := strings.IndexAny(p, "[#"); j >= 0 {
			parts[i] = p[:j]
		}
	}
	return strings.Join(parts, "/")
}

// put stores one record and what follows from it. It returns 0 for a run that was already deleted here.
func (s *service) put(t tx, p, j Row, r pawl.Record) (int64, error) {
	ws, ms := p.I("workspace_id"), r.At.UnixMilli()
	if r.Kind == pawl.RunStarted && r.N == 1 {
		if _, err := t.Run("INSERT INTO flowruns(workspace_id,program_id,journal_id,run,flow,version,started_ms,moved_at,from_run,from_path,by_name,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(journal_id,run) DO NOTHING",
			ws, p.I("id"), j.I("id"), r.Run, short(r.Workflow, 80), r.Version, ms, platform.Now(), short(r.Ref, 200), short(r.Path, 2000), short(person(r.By), 200), platform.Now()); err != nil {
			return 0, err
		}
	}
	run, err := t.One("SELECT id,status FROM flowruns WHERE journal_id=? AND run=?", j.I("id"), r.Run)
	if err != nil || run == nil {
		return 0, err
	}
	id := run.I("id")
	if len(r.Data) > wire.MaxData {
		r.Data = wire.Cut(r.Data)
	}
	r.Text = short(r.Text, 8000)
	mark, err := t.Insert("marks", Row{"workspace_id": ws, "run_id": id, "n": r.N, "body": js(r)})
	if err != nil {
		return 0, err
	}
	if words := searchable(r); words != "" {
		if _, err := t.Run("INSERT INTO found(rowid,body,run_id,workspace_id) VALUES(?,?,?,?)", mark, words, id, ws); err != nil {
			return 0, err
		}
	}
	var micros, tokens, asked int64
	if r.Used != nil {
		micros, tokens, asked = max(0, r.Used.Micros), max(0, r.Used.In)+max(0, r.Used.Out), int64(max(0, r.Used.Requests))
	}
	if _, err := t.Run("UPDATE flowruns SET records=records+1,moved_at=?,micros=micros+?,tokens=tokens+?,asked=asked+? WHERE id=?", platform.Now(), micros, tokens, asked, id); err != nil {
		return 0, err
	}
	return id, s.stepTo(t, ws, id, ms, micros, r)
}

func searchable(r pawl.Record) string {
	w := []string{}
	if r.Kind == pawl.RunStarted {
		w = append(w, r.Run)
	}
	if len(r.Data) > 0 && !r.Copied {
		w = append(w, short(plain(r.Data), 20_000))
	}
	if r.Text != "" {
		w = append(w, r.Text)
	}
	if r.Wait != nil && r.Wait.Question != nil {
		w = append(w, r.Wait.Question.Title, r.Wait.Question.Text)
	}
	return strings.Join(w, "\n")
}

// stepTo moves the step of a record on, and with it the questions and the run.
func (s *service) stepTo(t tx, ws, run, ms, micros int64, r pawl.Record) error {
	step := func(status string, until int64, begin, end bool) error {
		if _, err := t.Run("INSERT INTO steps(workspace_id,run_id,path,place,status) VALUES(?,?,?,?,?) ON CONFLICT(run_id,path) DO NOTHING", ws, run, r.Path, place(r.Path), status); err != nil {
			return err
		}
		busy := "busy_ms"
		if end {
			busy = "busy_ms+CASE WHEN begun_ms>0 THEN max(0,?1-begun_ms) ELSE 0 END"
		}
		begun, tries := "begun_ms", int64(0)
		if status == "unknown" {
			begun = "0"
		}
		if begin {
			begun, tries = "?1", 1
		} else if end {
			begun = "0"
		}
		_, err := t.Run("UPDATE steps SET busy_ms="+busy+",begun_ms="+begun+",status=?2,until_ms=?3,tries=tries+?4,micros=micros+?5 WHERE run_id=?6 AND path=?7 AND ?1=?1", ms, status, until, tries, micros, run, r.Path)
		return err
	}
	closeAsks := func(path string) error {
		q, args := "UPDATE asks SET open=0 WHERE run_id=? AND open=1", []any{run}
		if path != "" {
			q, args = q+" AND path=?", append(args, path)
		}
		_, err := t.Run(q, args...)
		return err
	}
	unknown := func() error {
		if err := closeAsks(r.Path); err != nil {
			return err
		}
		title := "What has become of “" + last(r.Path) + "”?"
		_, err := t.Insert("asks", Row{"workspace_id": ws, "run_id": run, "path": r.Path, "kind": "unknown", "title": title, "body": r.Text, "call": short(r.Do, 80), "created_at": r.At.Unix()})
		return err
	}
	over := func(status string) error {
		if err := closeAsks(""); err != nil {
			return err
		}
		if _, err := t.Run("UPDATE steps SET status='dropped' WHERE run_id=? AND status IN ('running','waiting','event','question','retry')", run); err != nil {
			return err
		}
		_, err := t.Run("UPDATE flowruns SET status=?,ended_ms=?,error=?,error_path=? WHERE id=?", status, ms, r.Text, r.Path, run)
		return err
	}
	switch r.Kind {
	case pawl.StepStarted: // if the last try has no end, the program died, and nobody knows how much of the time was work
		return errors.Join(step("running", 0, true, false), closeAsks(r.Path))
	case pawl.StepDone:
		return errors.Join(step("done", 0, false, true), closeAsks(r.Path))
	case pawl.StepBroken:
		return step("retry", ms, false, true)
	case pawl.StepFailed:
		if r.Final {
			return errors.Join(step("failed", 0, false, true), closeAsks(r.Path))
		}
		until := ms
		if r.Next != nil {
			until = r.Next.UnixMilli()
		}
		return step("retry", until, false, true)
	case pawl.StepUnknown, pawl.CallUnknown:
		return errors.Join(step("unknown", 0, false, !died(r)), unknown())
	case pawl.Decided:
		st := "retry"
		if r.Do == "use" && r.Ref == "" {
			st = "done"
		} else if r.Do == "fail" {
			st = "failed"
		}
		return errors.Join(step(st, ms, false, false), closeAsks(r.Path))
	case pawl.WaitStarted:
		if r.Wait == nil {
			return nil
		}
		st, until := "waiting", int64(0)
		if r.Wait.Until != nil {
			until = r.Wait.Until.UnixMilli()
		}
		if r.Wait.For == "event" {
			st = "event"
		}
		if r.Wait.For == "answer" && r.Wait.Question != nil {
			st = "question"
			q := r.Wait.Question
			if err := closeAsks(r.Path); err != nil {
				return err
			}
			form := string(q.Form)
			if len(form) > wire.MaxData {
				form = "{}"
			}
			if _, err := t.Insert("asks", Row{"workspace_id": ws, "run_id": run, "path": r.Path, "kind": "question", "title": short(q.Title, 200), "body": short(q.Text, 8000), "form": form, "manager": b2i(q.Manager), "until_at": until / 1000, "created_at": r.At.Unix()}); err != nil {
				return err
			}
		}
		return step(st, until, false, false)
	case pawl.WaitOver:
		st := "done"
		if r.Do == "late" {
			st = "late"
		}
		return errors.Join(step(st, 0, false, false), closeAsks(r.Path))
	case pawl.CallDone, pawl.CallStarted, pawl.CallReleased:
		return step("running", 0, false, false)
	case pawl.UndoDone:
		return step("undone", 0, false, false)
	case pawl.UndoFailed:
		if r.Final {
			return step("stuck", 0, false, false)
		}
	case pawl.RunFailing, pawl.StopAsked:
		return closeAsks("")
	case pawl.RunDone:
		return over("done")
	case pawl.RunFailed:
		return over("failed")
	case pawl.RunStopped:
		return over("stopped")
	}
	return nil
}

// died reports whether the outcome is unknown because the program ended, and not because a service did not answer.
func died(r pawl.Record) bool { return strings.HasPrefix(r.Text, "the program ended") }

func last(path string) string { return path[strings.LastIndex(path, "/")+1:] }

// settle says in one word what an open run is doing.
func settle(t tx, run int64) error {
	_, err := t.Run(`UPDATE flowruns SET busy_ms=(SELECT COALESCE(SUM(busy_ms),0) FROM steps WHERE run_id=?1), state=CASE WHEN status<>'open' THEN status ELSE COALESCE((SELECT status FROM steps WHERE run_id=?1 AND status IN ('unknown','question','running','event','waiting','retry')
 ORDER BY CASE status WHEN 'unknown' THEN 1 WHEN 'question' THEN 2 WHEN 'running' THEN 3 WHEN 'event' THEN 4 WHEN 'waiting' THEN 5 ELSE 6 END LIMIT 1),'running') END WHERE id=?1`, run)
	return err
}

// tidy removes what is old: runs after the time of the workspace, requests that nobody fetched, and used nonces.
func (s *service) tidy() {
	now := platform.Now()
	_, _ = s.a.DB.Run("DELETE FROM nonces WHERE at<?", now-int64(2*wire.Skew/time.Second)-60)
	rs, _ := s.a.DB.All("SELECT id,user_id,kind FROM requests WHERE status IN ('new','sent') AND created_at<=?-CASE WHEN kind IN ('answer','resolve') THEN ? ELSE ? END", now, answersWithin, startsWithin)
	for _, r := range rs {
		if n, _ := s.a.DB.Changed("UPDATE requests SET status='expired',body='',done_at=? WHERE id=? AND status IN ('new','sent')", now, r.I("id")); n > 0 {
			s.a.Notify(r.I("user_id"), "The program did not fetch your request in time", requestHref(r))
		}
	}
	_, _ = s.a.DB.Run("DELETE FROM requests WHERE status NOT IN ('new','sent') AND created_at<?", now-90*86400)
	ws, _ := s.a.DB.All("SELECT * FROM workspaces")
	for _, w := range ws {
		s.forget(w, now)
	}
}

// keepDays is how long the runs of a workspace are kept.
func (s *service) keepDays(w Row) int64 {
	top := s.a.PlanOf(w).Limits["days"]
	if d := s.a.DB.Int("SELECT days FROM prefs WHERE workspace_id=?", w.I("id")); d > 0 && (d < top || top < 0) {
		return d
	}
	return top
}

func (s *service) forget(w Row, now int64) {
	days := s.keepDays(w)
	if days < 0 {
		return
	}
	rs, _ := s.a.DB.All("SELECT id FROM flowruns WHERE workspace_id=? AND status<>'open' AND ended_ms<? LIMIT 2000", w.I("id"), (now-days*86400)*1000)
	for _, r := range rs {
		_ = s.tx(func(t tx) error { return erase(t, r.I("id")) })
	}
}

func erase(t tx, run int64) error {
	_, e1 := t.Run("DELETE FROM found WHERE rowid IN (SELECT id FROM marks WHERE run_id=?)", run)
	_, e2 := t.Run("DELETE FROM requests WHERE run_id=?", run)
	_, e3 := t.Run("DELETE FROM flowruns WHERE id=?", run)
	return errors.Join(e1, e2, e3)
}
