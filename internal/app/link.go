package app

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

func (s *service) linkRoutes() {
	s.a.Mux.HandleFunc("POST "+wire.HelloPath, s.link(s.hello))
	s.a.Mux.HandleFunc("POST "+wire.RecordsPath, s.link(s.records))
	s.a.Mux.HandleFunc("POST "+wire.WaitPath, s.link(s.wait))
	s.a.Mux.HandleFunc("POST "+wire.ReplyPath, s.link(s.reply))
}

func no(code, text string) wire.Back { return wire.Back{Code: code, Text: text} }

// link checks the signature of a program and signs the answer.
func (s *service) link(f func(r *http.Request, p Row, body []byte) wire.Back) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		plain := func(status int, text string) { // nobody we know, so there is nothing to sign with
			ip := (&platform.Ctx{W: w, R: r, App: s.a}).IP()
			if !s.a.Allow("link:"+ip, 60, time.Minute) {
				status, text = 429, "too many requests"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(wire.Back{Code: wire.CodeForm, Text: text})
		}
		p, err := s.a.DB.One("SELECT p.*,w.status AS workspace FROM programs p JOIN workspaces w ON w.id=p.workspace_id WHERE p.key_id=?", r.Header.Get(wire.HeadKey))
		at, nonce := r.Header.Get(wire.HeadTime), r.Header.Get(wire.HeadNonce)
		if err != nil || p == nil || len(nonce) < 16 || len(nonce) > 64 {
			plain(401, "the key is not known")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, wire.MaxBody+1))
		if err != nil || len(body) > wire.MaxBody {
			plain(413, "the request is too large or broke off")
			return
		}
		secret := s.a.Open(p.S("secret"))
		if secret == "" || !wire.Same(r.Header.Get(wire.HeadSign), wire.SignRequest(secret, r.URL.Path, at, nonce, body)) {
			plain(401, "the signature does not fit")
			return
		}
		back := s.admit(p, at, nonce)
		if back.Code == "" {
			back = f(r, p, body)
		}
		back.Now = time.Now().UTC()
		b, _ := json.Marshal(back)
		status := 200
		if back.Code != "" {
			status = 409
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(wire.HeadSign, wire.SignBack(secret, nonce, status, b))
		w.WriteHeader(status)
		_, _ = w.Write(b)
	}
}

func (s *service) admit(p Row, at, nonce string) wire.Back {
	ms, err := strconv.ParseInt(at, 10, 64)
	if d := time.Since(time.UnixMilli(ms)); err != nil || d > wire.Skew || d < -wire.Skew {
		return no(wire.CodeClock, "the clocks are too far apart")
	}
	if n, err := s.a.DB.Changed("INSERT INTO nonces(nonce,at) VALUES(?,?) ON CONFLICT DO NOTHING", p.S("key_id")+nonce, platform.Now()); err != nil || n == 0 {
		return no(wire.CodeReplay, "this request was seen before")
	}
	if p.I("revoked_at") > 0 {
		return no(wire.CodeRevoked, "the key of this program was taken back")
	}
	if p.S("workspace") != "active" {
		return no(wire.CodeQuota, "the workspace is suspended")
	}
	return wire.Back{}
}

func (s *service) journal(p Row, name string) Row {
	j, err := s.a.DB.One("SELECT * FROM journals WHERE program_id=? AND journal=?", p.I("id"), name)
	if err != nil {
		return nil
	}
	return j
}

// sees notes a sign of life.
func (s *service) sees(p Row, journal int64) {
	now := platform.Now()
	_, _ = s.a.DB.Run("UPDATE programs SET seen_at=? WHERE id=?", now, p.I("id"))
	_, _ = s.a.DB.Run("UPDATE journals SET seen_at=? WHERE id=?", now, journal)
}

func (s *service) hello(_ *http.Request, p Row, body []byte) wire.Back {
	var h wire.Hello
	if err := json.Unmarshal(body, &h); err != nil {
		return no(wire.CodeForm, "the greeting cannot be read: "+short(err.Error(), 200))
	}
	switch {
	case h.Protocol != wire.Version:
		return no(wire.CodeForm, "the library of this program is too old or too new for this studio")
	case h.Journal == "" || len(h.Journal) > 100:
		return no(wire.CodeForm, "the journal has no name")
	case len(h.Flows) > 200:
		return no(wire.CodeForm, "a program can have 200 workflows")
	}
	kinds := []string{}
	for _, k := range []string{wire.Start, wire.Answer, wire.Resolve, wire.Stop, wire.Repeat} {
		if slices.Contains(h.Offers, k) {
			kinds = append(kinds, k)
		}
	}
	graphs := []pawl.Graph{}
	for _, g := range h.Flows {
		if !tame(g) {
			return no(wire.CodeForm, "the workflow "+short(g.Name, 80)+" is too large, or a name in it is not allowed")
		}
		graphs = append(graphs, g)
	}
	now, cursor := platform.Now(), int64(0)
	err := s.tx(func(t tx) error {
		if _, err := t.Run("INSERT INTO journals(workspace_id,program_id,journal,seen_at) VALUES(?,?,?,?) ON CONFLICT(program_id,journal) DO UPDATE SET seen_at=excluded.seen_at", p.I("workspace_id"), p.I("id"), h.Journal, now); err != nil {
			return err
		}
		j, err := t.One("SELECT cursor FROM journals WHERE program_id=? AND journal=?", p.I("id"), h.Journal)
		if err != nil {
			return err
		}
		cursor = j.I("cursor")
		if _, err := t.Run("UPDATE programs SET seen_at=?,up_at=?,host=?,offers=?,held='' WHERE id=?", now, now, short(h.Host, 80), strings.Join(kinds, ","), p.I("id")); err != nil {
			return err
		}
		if _, err := t.Run("UPDATE flows SET offered=0 WHERE program_id=?", p.I("id")); err != nil {
			return err
		}
		for _, g := range graphs {
			if _, err := t.Run("INSERT INTO flows(workspace_id,program_id,name,version,about,graph,offered,seen_at) VALUES(?,?,?,?,?,?,1,?) ON CONFLICT(program_id,name,version) DO UPDATE SET about=excluded.about,graph=excluded.graph,offered=1,seen_at=excluded.seen_at",
				p.I("workspace_id"), p.I("id"), g.Name, g.Version, short(g.About, 500), js(g), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("hello", "err", err)
		return no(wire.CodeBusy, "the studio cannot write at the moment")
	}
	s.moved(p.I("workspace_id"), 0)
	return wire.Back{Cursor: cursor}
}

func (s *service) records(_ *http.Request, p Row, body []byte) wire.Back {
	var b wire.Batch
	if err := json.Unmarshal(body, &b); err != nil {
		return no(wire.CodeForm, "the records cannot be read")
	}
	j := s.journal(p, b.Journal)
	if j == nil {
		return no(wire.CodeForm, "this journal has not said hello")
	}
	s.sees(p, j.I("id"))
	back, runs := s.take(p, j, b)
	for _, id := range runs {
		s.moved(p.I("workspace_id"), id)
	}
	return back
}

// ring wakes the program if it listens.
func (s *service) ring(program int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch := s.bells[program]; ch != nil {
		close(ch)
		delete(s.bells, program)
	}
}

func (s *service) bell(program int64) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bells[program] == nil {
		s.bells[program] = make(chan struct{})
	}
	return s.bells[program]
}

// Times in seconds. A request that starts something must not surprise anybody later.
const (
	startsWithin  = 15 * 60
	answersWithin = 7 * 86400
	sentAgain     = 30
)

func (s *service) wait(r *http.Request, p Row, body []byte) wire.Back {
	var w wire.Wait
	if err := json.Unmarshal(body, &w); err != nil {
		return no(wire.CodeForm, "this cannot be read")
	}
	j := s.journal(p, w.Journal)
	if j == nil {
		return no(wire.CodeForm, "this journal has not said hello")
	}
	end := time.Now().Add(time.Duration(min(max(w.Seconds, 0), 30)) * time.Second)
	for round := 0; ; round++ {
		if round%10 == 0 {
			s.sees(p, j.I("id"))
		}
		bell := s.bell(p.I("id"))
		if s.a.DB.Int("SELECT revoked_at FROM programs WHERE id=?", p.I("id")) > 0 || s.a.DB.Int("SELECT COUNT(*) FROM programs WHERE id=?", p.I("id")) == 0 {
			return no(wire.CodeRevoked, "the key of this program was taken back")
		}
		reqs, err := s.pick(p, j)
		if err != nil {
			slog.Error("requests", "err", err)
			return no(wire.CodeBusy, "the studio cannot write at the moment")
		}
		left := time.Until(end)
		if len(reqs) > 0 || left <= 0 {
			return wire.Back{Requests: reqs}
		}
		t := time.NewTimer(min(left, time.Second))
		select {
		case <-bell:
		case <-t.C:
		case <-r.Context().Done():
			return wire.Back{}
		case <-s.bg.Done():
			return wire.Back{}
		}
		t.Stop()
	}
}

// pick takes the requests that are new, or were sent and never answered.
func (s *service) pick(p, j Row) ([]wire.Request, error) {
	if s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE program_id=? AND status IN ('new','sent')", p.I("id")) == 0 {
		return nil, nil
	}
	now, out := platform.Now(), []wire.Request{}
	err := s.tx(func(t tx) error {
		rs, err := t.All("SELECT q.*,u.name AS person FROM requests q JOIN users u ON u.id=q.user_id WHERE q.program_id=? AND q.journal_id=? AND (q.status='new' OR q.status='sent' AND q.sent_at<=?) AND q.created_at>?-CASE WHEN q.kind IN ('answer','resolve') THEN ? ELSE ? END ORDER BY q.id LIMIT 20",
			p.I("id"), j.I("id"), now-sentAgain, now, answersWithin, startsWithin)
		if err != nil {
			return err
		}
		for _, r := range rs {
			var q wire.Request
			if err := json.Unmarshal([]byte(s.a.Open(r.S("body"))), &q); err != nil {
				continue
			}
			q.ID, q.Kind, q.By = r.S("uid"), r.S("kind"), short(r.S("person"), 80)
			if _, err := t.Run("UPDATE requests SET status='sent',sent_at=? WHERE id=?", now, r.I("id")); err != nil {
				return err
			}
			out = append(out, q)
		}
		return nil
	})
	return out, err
}

func (s *service) reply(_ *http.Request, p Row, body []byte) wire.Back {
	var r wire.Reply
	if err := json.Unmarshal(body, &r); err != nil {
		return no(wire.CodeForm, "this cannot be read")
	}
	q, err := s.a.DB.One("SELECT * FROM requests WHERE uid=? AND program_id=?", r.ID, p.I("id"))
	if err != nil || q == nil {
		return wire.Back{}
	}
	st := "refused"
	if r.OK {
		st = "done"
	}
	// what a person has typed is no longer needed here
	n, err := s.a.DB.Changed("UPDATE requests SET status=?,reply=?,result=?,done_at=?,body='' WHERE id=? AND status='sent'", st, short(r.Text, 500), short(r.Run, 200), platform.Now(), q.I("id"))
	if err != nil {
		return no(wire.CodeBusy, "the studio cannot write at the moment")
	}
	if n > 0 {
		if !r.OK {
			s.a.Notify(q.I("user_id"), "The program did not do it: "+short(r.Text, 160), requestHref(q))
		}
		s.moved(p.I("workspace_id"), q.I("run_id"))
	}
	return wire.Back{}
}

func requestHref(q Row) string { return "/app/requests/" + q.S("id") }

// tame reports whether a graph can be stored and drawn.
func tame(g pawl.Graph) bool {
	n := 0
	name := func(s string) bool { return s != "" && len(s) <= 300 && !strings.ContainsAny(s, "/#[]\x00") }
	var look func(ps []pawl.Part, d int) bool
	look = func(ps []pawl.Part, d int) bool {
		if d > 12 {
			return false
		}
		for _, p := range ps {
			if n++; n > 400 || !name(p.Name) || !slices.Contains([]string{"step", "all", "each", "branch", "loop", "sleep", "event", "ask"}, p.Kind) || len(p.About) > 2000 {
				return false
			}
			for _, w := range p.Ways {
				if len(w.Label) > 300 || !look(w.Parts, d+1) {
					return false
				}
			}
		}
		return true
	}
	return name(g.Name) && g.Version > 0 && len(js(g)) <= 400_000 && look(g.Parts, 0)
}
