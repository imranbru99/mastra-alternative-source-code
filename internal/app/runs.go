package app

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// dress adds what lists show to runs.
func (s *service) dress(rs []Row) error {
	for _, r := range rs {
		r["Busy"], r["Cost"], r["State"] = length(r.I("busy_ms")), dollars(r.I("micros")), word(r.S("state"))
		r["Started"] = r.I("started_ms") / 1000
		if r.S("status") != "open" {
			r["Took"] = length(r.I("ended_ms") - r.I("started_ms"))
		} else {
			r["Took"] = length(platform.Now()*1000 - r.I("started_ms"))
		}
	}
	return s.teeth(rs)
}

var stateFilters = map[string]string{
	"": "1", "open": "r.status='open'", "person": "r.status='open' AND r.state IN ('question','unknown')", "waiting": "r.status='open' AND r.state IN ('event','waiting','retry')",
	"working": "r.status='open' AND r.state='running'", "done": "r.status='done'", "failed": "r.status='failed'", "stopped": "r.status='stopped'",
}

// history finds runs. words are looked for in inputs, outputs, errors, notes and questions.
func (s *service) history(ws int64, state, flow, words string, program, before int64, limit int) ([]Row, error) {
	where, args := []string{"r.workspace_id=?"}, []any{ws}
	f, ok := stateFilters[state]
	if !ok {
		f = "1"
	}
	where = append(where, f)
	if flow != "" {
		where, args = append(where, "r.flow=?"), append(args, flow)
	}
	if program > 0 {
		where, args = append(where, "r.program_id=?"), append(args, program)
	}
	if before > 0 {
		where, args = append(where, "r.id<?"), append(args, before)
	}
	if words = short(words, 200); words != "" {
		if utf8.RuneCountInString(words) >= 3 {
			where, args = append(where, "r.id IN (SELECT run_id FROM found WHERE found MATCH ? AND workspace_id=?)"), append(args, `"`+strings.ReplaceAll(words, `"`, `""`)+`"`, ws)
		} else { // too short for the index
			where, args = append(where, "r.id IN (SELECT run_id FROM found WHERE workspace_id=? AND instr(body,?)>0)"), append(args, ws, words)
		}
	}
	return s.a.DB.All("SELECT r.*,p.name AS program FROM flowruns r JOIN programs p ON p.id=r.program_id WHERE "+strings.Join(where, " AND ")+" ORDER BY r.id DESC LIMIT ?", append(args, limit)...)
}

func (s *service) graphOf(r Row) (pawl.Graph, bool) {
	f, _ := s.a.DB.One("SELECT graph FROM flows WHERE program_id=? AND name=? AND version=?", r.I("program_id"), r.S("flow"), r.I("version"))
	return readGraph(f.S("graph")), f != nil
}

func (s *service) runRoutes() {
	a := s.a
	a.Member("GET /app/history", "viewer", func(c *ctx) error {
		before := Row{"n": c.F("before")}.I("n")
		rs, err := s.history(c.WSID(), c.F("state"), c.F("flow"), c.F("q"), 0, before, 31)
		if err != nil {
			return err
		}
		next := ""
		if len(rs) == 31 {
			rs = rs[:30]
			q := url.Values{"state": {c.F("state")}, "flow": {c.F("flow")}, "q": {c.F("q")}, "before": {rs[29].S("id")}}
			next = "/app/history?" + q.Encode()
		}
		if err := s.dress(rs); err != nil {
			return err
		}
		fs, _ := a.DB.All("SELECT DISTINCT flow FROM flowruns WHERE workspace_id=? ORDER BY flow", c.WSID())
		return c.Render("history", Row{"Title": "Runs", "Rows": rs, "Q": c.F("q"), "State": c.F("state"), "Flow": c.F("flow"), "Flows": fs, "Next": next, "Later": before > 0,
			"States": [][2]string{{"", "All"}, {"person", "Need somebody"}, {"working", "At work"}, {"waiting", "Waiting"}, {"done", "Finished"}, {"failed", "Failed"}, {"stopped", "Stopped"}}})
	})
	a.Member("GET /app/history/export.csv", "viewer", func(c *ctx) error {
		rs, err := s.history(c.WSID(), c.F("state"), c.F("flow"), c.F("q"), 0, 0, 50_000)
		if err != nil {
			return err
		}
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", `attachment; filename="runs.csv"`)
		w := csv.NewWriter(c.W)
		_ = w.Write([]string{"run", "program", "workflow", "version", "status", "state", "started", "ended", "work_ms", "tokens", "dollars", "failed_step", "error"})
		for _, r := range rs {
			end := ""
			if r.I("ended_ms") > 0 {
				end = stamp(r.I("ended_ms"))
			}
			_ = w.Write([]string{safe(r.S("run")), safe(r.S("program")), safe(r.S("flow")), r.S("version"), r.S("status"), r.S("state"), stamp(r.I("started_ms")), end, r.S("busy_ms"), r.S("tokens"), fmt.Sprintf("%.6f", float64(r.I("micros"))/1e6), safe(r.S("error_path")), safe(r.S("error"))})
		}
		w.Flush()
		return w.Error()
	})
	a.Member("GET /app/history/{id}", "viewer", func(c *ctx) error {
		r, err := s.run(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		return s.showRun(c, r)
	})
	a.Member("GET /app/history/{id}/run.json", "viewer", func(c *ctx) error {
		r, err := s.run(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		recs, err := s.recordsOf(r.I("id"))
		if err != nil {
			return err
		}
		c.W.Header().Set("Content-Disposition", `attachment; filename="run-`+r.S("id")+`.json"`)
		return c.JSON(200, Row{"run": publicRun(r), "records": recs})
	})
	a.Member("GET /app/history/{id}/compare", "viewer", func(c *ctx) error { return s.compare(c) })
	a.Member("POST /app/history/{id}/stop", "editor", func(c *ctx) error {
		r, err := s.openRun(c)
		if err != nil {
			return err
		}
		if s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE run_id=? AND kind='stop' AND status IN ('new','sent')", r.I("id")) > 0 {
			return userErr("The stop is already on its way.")
		}
		_, err = s.ask(c, r, wire.Stop, wire.Request{Run: r.S("run"), Text: short(c.F("why"), 500), Undo: c.F("undo") != ""}, Row{"journal_id": r.I("journal_id"), "run_id": r.I("id"), "flow": r.S("flow")})
		if err != nil {
			return err
		}
		c.Audit("run.stop", r.S("run"))
		return c.Go(runHref(r.I("id")), "The program was asked to stop the run.")
	})
	a.Member("POST /app/history/{id}/repeat", "editor", func(c *ctx) error {
		r, err := s.run(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if r.S("status") == "open" {
			return userErr("The run is not over yet. Stop it first.")
		}
		if err := a.CheckQuota(c.WSID(), "runs"); err != nil {
			return err
		}
		path := c.R.PostFormValue("path")
		if path != "" && a.DB.Int("SELECT COUNT(*) FROM steps WHERE run_id=? AND path=?", r.I("id"), path) == 0 {
			return userErr("This run never came to that step.")
		}
		id, err := s.ask(c, r, wire.Repeat, wire.Request{Run: r.S("run"), Path: path}, Row{"journal_id": r.I("journal_id"), "flow": r.S("flow"), "path": path})
		if err != nil {
			return err
		}
		c.Audit("run.repeat", r.S("run")+" from "+path)
		return c.Go(fmt.Sprintf("/app/requests/%d", id), "")
	})
	a.Member("POST /app/history/{id}/delete", "manager", func(c *ctx) error {
		r, err := s.run(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if r.S("status") == "open" {
			return userErr("The run is not over yet. Stop it first.")
		}
		if err := s.tx(func(t tx) error { return erase(t, r.I("id")) }); err != nil {
			return err
		}
		c.Audit("run.delete", r.S("run"))
		return c.Go("/app/history", "The run was deleted here. The journal of the program is untouched.")
	})
	a.Member("POST /app/history/{id}/explain", "editor", s.explain)
	a.Member("GET /app/requests/{id}", "viewer", func(c *ctx) error {
		q, err := got(a.DB.One("SELECT q.*,p.name AS program,p.seen_at,p.revoked_at,u.name AS person,(SELECT r.id FROM flowruns r WHERE r.journal_id=q.journal_id AND r.run=q.result) AS arrived FROM requests q JOIN programs p ON p.id=q.program_id JOIN users u ON u.id=q.user_id WHERE q.id=? AND q.workspace_id=?", c.ID("id"), c.WSID()))
		if err != nil {
			return err
		}
		if q.I("arrived") > 0 && q.S("status") == "done" {
			return c.Go(runHref(q.I("arrived")), "")
		}
		return c.Render("request", Row{"Title": "Request to " + q.S("program"), "Req": q, "On": connected(q)})
	})
	a.Member("POST /app/requests/{id}/withdraw", "editor", func(c *ctx) error {
		n, err := a.DB.Changed("UPDATE requests SET status='withdrawn',body='',done_at=? WHERE id=? AND workspace_id=? AND status='new'", platform.Now(), c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		if n == 0 {
			return userErr("It is too late, the program has fetched it.")
		}
		return c.Go("/app/requests/"+c.R.PathValue("id"), "Withdrawn. The program will not see it.")
	})
}

func (s *service) openRun(c *ctx) (Row, error) {
	r, err := s.run(c.WSID(), c.ID("id"))
	if err == nil && r.S("status") != "open" {
		err = userErr("The run is over.")
	}
	return r, err
}

func stamp(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z") }

// safe stops spreadsheet programs from running a text as a formula.
func safe(s string) string {
	t := strings.TrimLeft(s, " \t\r\n\u00a0\ufeff\u3000")
	if t != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(t)[0]) || s != "" && strings.ContainsRune("\t\r", rune(s[0])) {
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return "'" + s
		}
	}
	return s
}

func (s *service) showRun(c *ctx, r Row) error {
	id := r.I("id")
	recs, err := s.recordsOf(id)
	if err != nil {
		return err
	}
	g, known := s.graphOf(r)
	ended := r.S("status") != "open"
	v := look(recs, parts(g), time.Now().UnixMilli(), ended)
	steps, err := s.a.DB.All("SELECT place,status FROM steps WHERE run_id=?", id)
	if err != nil {
		return err
	}
	if err := s.dress([]Row{r}); err != nil {
		return err
	}
	asks, err := s.asksOf(c, "a.run_id=?", id)
	if err != nil {
		return err
	}
	reqs, _ := s.a.DB.All("SELECT q.*,u.name AS person FROM requests q JOIN users u ON u.id=q.user_id WHERE q.run_id=? AND q.status IN ('new','sent') ORDER BY q.id", id)
	als, _ := s.a.DB.All("SELECT * FROM alarms WHERE run_id=? ORDER BY id", id)
	others, _ := s.a.DB.All("SELECT id,run,status,state,started_ms FROM flowruns WHERE program_id=? AND flow=? AND id<>? ORDER BY id DESC LIMIT 30", r.I("program_id"), r.S("flow"), id)
	kids, _ := s.a.DB.All("SELECT id,run,status FROM flowruns WHERE journal_id=? AND from_run=? ORDER BY id LIMIT 20", r.I("journal_id"), r.S("run"))
	var parent Row
	if r.S("from_run") != "" {
		parent, _ = s.a.DB.One("SELECT id,run FROM flowruns WHERE journal_id=? AND run=?", r.I("journal_id"), r.S("from_run"))
	}
	var books []Row
	if r.S("status") == "failed" {
		books = s.runbooks(c.WSID(), r)
	}
	starts := []string{}
	for _, x := range v.Steps {
		if x.Kind != "loop" && x.Kind != "all" && x.Kind != "each" {
			starts = append(starts, x.Path)
		}
	}
	shown := ""
	if q := c.F("step"); slices.ContainsFunc(v.Steps, func(x *stepView) bool { return x.Path == q }) {
		shown = q
	}
	ready := c.WS.S("llm_base") != "" && c.WS.S("llm_model") != "" || s.a.Cfg.LLMBase != "" && s.a.Cfg.LLMModel != ""
	return c.Render("run", Row{"Title": r.S("flow"), "Run": r, "View": v, "Drawing": drawGraph(g, statuses(steps)), "Known": known, "Asks": asks, "Requests": reqs, "Alarms": als, "Others": others, "Kids": kids, "Parent": parent, "Books": books, "Starts": starts, "Shown": shown,
		"On": connected(r), "Ended": ended, "Stop": offers(r, wire.Stop), "Repeat": offers(r, wire.Repeat), "Model": ready})
}

func (s *service) runbooks(ws int64, r Row) []Row {
	all, _ := s.a.DB.All("SELECT * FROM runbooks WHERE workspace_id=? AND (flow='' OR flow=?) AND (step='' OR step=?) ORDER BY id LIMIT 200", ws, r.S("flow"), place(r.S("error_path")))
	text := strings.ToLower(r.S("error"))
	return slices.DeleteFunc(all, func(b Row) bool { return !strings.Contains(text, strings.ToLower(strings.TrimSpace(b.S("words")))) })
}

// compared is a step in two runs.
type compared struct {
	Path, A, B    string
	BusyA, BusyB  string
	Same          bool
	OutA, OutB    []diffLine
	First         bool
	TriesA, Tries int
}

type diffLine struct {
	Text string
	Own  bool // only on this side
}

func (s *service) compare(c *ctx) error {
	a, err := s.run(c.WSID(), c.ID("id"))
	if err != nil {
		return err
	}
	b, err := s.run(c.WSID(), Row{"n": c.F("with")}.I("n"))
	if err != nil {
		return err
	}
	views := [2]runView{}
	for i, r := range []Row{a, b} {
		recs, err := s.recordsOf(r.I("id"))
		if err != nil {
			return err
		}
		g, _ := s.graphOf(r)
		views[i] = look(recs, parts(g), time.Now().UnixMilli(), r.S("status") != "open")
	}
	if err := s.dress([]Row{a, b}); err != nil {
		return err
	}
	other := map[string]*stepView{}
	for _, x := range views[1].Steps {
		other[x.Path] = x
	}
	out, found := []compared{}, false
	add := func(path string, x, y *stepView) {
		z := compared{Path: path, A: "not reached", B: "not reached"}
		var l, r string
		if x != nil {
			z.A, z.BusyA, z.TriesA, l = word(x.Status), length(x.Busy), x.Tries, x.Out+x.Text
		}
		if y != nil {
			z.B, z.BusyB, z.Tries, r = word(y.Status), length(y.Busy), y.Tries, y.Out+y.Text
		}
		z.Same = x != nil && y != nil && l == r && x.Status == y.Status
		if !z.Same {
			z.OutA, z.OutB = diff(l, r)
			z.First, found = !found, true
		}
		out = append(out, z)
	}
	for _, x := range views[0].Steps {
		add(x.Path, x, other[x.Path])
		delete(other, x.Path)
	}
	for _, y := range views[1].Steps {
		if other[y.Path] != nil {
			add(y.Path, nil, y)
		}
	}
	inA, inB := diff(views[0].Input, views[1].Input)
	outA, outB := diff(views[0].Output, views[1].Output)
	return c.Render("compare", Row{"Title": "Two runs of " + a.S("flow"), "Left": a, "Right": b, "Both": []Row{a, b}, "Steps": out, "InA": inA, "InB": inB, "OutA": outA, "OutB": outB, "SameIn": views[0].Input == views[1].Input, "SameOut": views[0].Output == views[1].Output})
}

// diff marks the lines that are only on one side.
func diff(a, b string) (l, r []diffLine) {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	if a == "" {
		x = nil
	}
	if b == "" {
		y = nil
	}
	x, y = x[:min(len(x), 600)], y[:min(len(y), 600)]
	best := make([][]int, len(x)+1)
	for i := range best {
		best[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				best[i][j] = best[i+1][j+1] + 1
			} else {
				best[i][j] = max(best[i+1][j], best[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			l, r = append(l, diffLine{short(x[i], 2000), false}), append(r, diffLine{short(y[j], 2000), false})
			i, j = i+1, j+1
		case i < len(x) && (j == len(y) || best[i+1][j] >= best[i][j+1]):
			l = append(l, diffLine{short(x[i], 2000), true})
			i++
		default:
			r = append(r, diffLine{short(y[j], 2000), true})
			j++
		}
	}
	return l, r
}

func publicRun(r Row) Row {
	out := Row{"id": r.I("id"), "run": r.S("run"), "program": r.S("program"), "workflow": r.S("flow"), "version": r.I("version"), "status": r.S("status"), "state": r.S("state"), "started": stamp(r.I("started_ms")),
		"work_ms": r.I("busy_ms"), "tokens": r.I("tokens"), "dollars": float64(r.I("micros")) / 1e6}
	if r.I("ended_ms") > 0 {
		out["ended"] = stamp(r.I("ended_ms"))
	}
	for k, v := range map[string]string{"error": "error", "failed_step": "error_path", "repeats": "from_run", "from_step": "from_path", "by": "by_name"} {
		if r.S(v) != "" {
			out[k] = r.S(v)
		}
	}
	return out
}

func (s *service) apiRoutes() {
	a := s.a
	a.API("GET /api/v1/flows", "viewer", func(c *ctx) error {
		rs, err := a.DB.All("SELECT f.id,f.name,f.version,f.about,f.offered,f.graph,p.name AS program,p.seen_at,p.revoked_at FROM flows f JOIN programs p ON p.id=f.program_id WHERE f.workspace_id=? ORDER BY f.id", c.WSID())
		if err != nil {
			return err
		}
		for i, r := range rs {
			rs[i] = Row{"id": r.I("id"), "workflow": r.S("name"), "version": r.I("version"), "about": r.S("about"), "program": r.S("program"), "offered": r.B("offered"), "connected": connected(r), "input": readGraph(r.S("graph")).Input}
		}
		return c.JSON(200, Row{"data": rs})
	})
	a.API("GET /api/v1/history", "viewer", func(c *ctx) error {
		rs, err := s.history(c.WSID(), c.F("state"), c.F("workflow"), c.F("q"), 0, Row{"n": c.F("before")}.I("n"), 50)
		if err != nil {
			return err
		}
		for i, r := range rs {
			rs[i] = publicRun(r)
		}
		return c.JSON(200, Row{"data": rs})
	})
	a.API("GET /api/v1/history/{id}", "viewer", func(c *ctx) error {
		r, err := s.run(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		recs, err := s.recordsOf(r.I("id"))
		if err != nil {
			return err
		}
		return c.JSON(200, Row{"run": publicRun(r), "records": recs})
	})
	a.API("POST /api/v1/starts", "editor", func(c *ctx) error {
		var in struct {
			Workflow, Program string
			Input             json.RawMessage
		}
		if json.NewDecoder(c.R.Body).Decode(&in) != nil || in.Workflow == "" || len(in.Input) == 0 {
			return userErr("Send a JSON object with workflow and input, and with program if several have the same workflow.")
		}
		fs, err := a.DB.All("SELECT f.id FROM flows f JOIN programs p ON p.id=f.program_id WHERE f.workspace_id=? AND f.name=? AND (?='' OR p.name=?) AND f.offered=1 AND p.revoked_at=0 AND f.version=(SELECT MAX(version) FROM flows g WHERE g.program_id=f.program_id AND g.name=f.name)", c.WSID(), in.Workflow, in.Program, in.Program)
		if err != nil {
			return err
		}
		if len(fs) != 1 {
			return userErr("%s offer this workflow. Name exactly one that does.", plural(int64(len(fs)), "program", "programs"))
		}
		f, err := s.flow(c.WSID(), fs[0].I("id"))
		if err != nil {
			return err
		}
		if err := checked(readGraph(f.S("graph")).Input, in.Input); err != nil {
			return err
		}
		id, err := s.askStart(c, f, in.Input)
		if err != nil {
			return err
		}
		c.Audit("run.start", in.Workflow+" (API)")
		return c.JSON(202, Row{"id": id, "status": "new"})
	})
	a.API("GET /api/v1/starts/{id}", "viewer", func(c *ctx) error {
		q, err := got(a.DB.One("SELECT q.*,(SELECT r.id FROM flowruns r WHERE r.journal_id=q.journal_id AND r.run=q.result) AS arrived FROM requests q WHERE q.id=? AND q.workspace_id=? AND q.kind='start'", c.ID("id"), c.WSID()))
		if err != nil {
			return err
		}
		out := Row{"id": q.I("id"), "workflow": q.S("flow"), "status": q.S("status"), "reply": q.S("reply")}
		if q.I("arrived") > 0 {
			out["run"] = q.I("arrived")
		}
		return c.JSON(200, out)
	})
}
