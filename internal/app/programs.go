package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

func newKey() wire.Key { return wire.Key{ID: platform.Token(8), Secret: platform.Token(32)} }

func (s *service) addProgram(ws, user int64, name string) (int64, wire.Key, error) {
	k := newKey()
	id, err := s.a.DB.Insert("programs", Row{"workspace_id": ws, "name": name, "key_id": k.ID, "secret": s.a.Seal(k.Secret), "created_by": user, "created_at": platform.Now()})
	return id, k, err
}

func (s *service) programRoutes() {
	a := s.a
	page := func(c *ctx, key string, id int64) error {
		ps, err := a.DB.All("SELECT p.*,(SELECT COUNT(*) FROM flows f WHERE f.program_id=p.id AND f.offered=1) AS flows,(SELECT COUNT(*) FROM flowruns r WHERE r.program_id=p.id) AS runs,(SELECT COUNT(*) FROM requests q WHERE q.program_id=p.id AND q.status IN ('new','sent')) AS waiting FROM programs p WHERE p.workspace_id=? ORDER BY p.id", c.WSID())
		if err != nil {
			return err
		}
		for _, p := range ps {
			p["On"] = connected(p)
			p["Offers"] = strings.ReplaceAll(p.S("offers"), ",", ", ")
		}
		w, _ := a.DB.One("SELECT * FROM workspaces WHERE id=?", c.WSID())
		return c.Render("programs", Row{"Title": "Programs", "Rows": ps, "Key": key, "KeyFor": id, "Base": a.Cfg.BaseURL, "Days": s.keepDays(w), "Most": a.PlanOf(w).Limits["days"]})
	}
	a.Member("GET /app/programs", "viewer", func(c *ctx) error { return page(c, "", 0) })
	a.Member("POST /app/programs", "manager", func(c *ctx) error {
		name := short(c.F("name"), 60)
		if name == "" {
			return userErr("Give the program a name.")
		}
		w, err := a.DB.One("SELECT * FROM workspaces WHERE id=?", c.WSID())
		if err != nil {
			return err
		}
		if lim := a.PlanOf(w).Limits["programs"]; lim >= 0 && a.DB.Int("SELECT COUNT(*) FROM programs WHERE workspace_id=?", c.WSID()) >= lim {
			return userErr("Your plan includes %s. Upgrade to connect more.", plural(lim, "program", "programs"))
		}
		id, k, err := s.addProgram(c.WSID(), c.UID(), name)
		if err != nil {
			return err
		}
		c.Audit("program.create", name)
		return page(c, k.String(), id)
	})
	a.Member("POST /app/programs/{id}/key", "manager", func(c *ctx) error {
		p, err := s.program(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		k := newKey()
		if _, err := a.DB.Run("UPDATE programs SET key_id=?,secret=?,revoked_at=0,seen_at=0 WHERE id=?", k.ID, a.Seal(k.Secret), p.I("id")); err != nil {
			return err
		}
		s.ring(p.I("id"))
		c.Audit("program.key", p.S("name"))
		return page(c, k.String(), p.I("id"))
	})
	a.Member("POST /app/programs/{id}/revoke", "manager", func(c *ctx) error {
		p, err := s.program(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if _, err := a.DB.Run("UPDATE programs SET revoked_at=? WHERE id=? AND revoked_at=0", platform.Now(), p.I("id")); err != nil {
			return err
		}
		s.ring(p.I("id"))
		c.Audit("program.revoke", p.S("name"))
		return c.Go("/app/programs", "The key was taken back. The program works on, but nothing of it arrives here any more.")
	})
	a.Member("POST /app/programs/{id}/delete", "manager", func(c *ctx) error {
		p, err := s.program(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if err := s.tx(func(t tx) error {
			_, e1 := t.Run("DELETE FROM found WHERE rowid IN (SELECT m.id FROM marks m JOIN flowruns r ON r.id=m.run_id WHERE r.program_id=?)", p.I("id"))
			_, e2 := t.Run("DELETE FROM programs WHERE id=?", p.I("id"))
			return errors.Join(e1, e2)
		}); err != nil {
			return err
		}
		s.ring(p.I("id"))
		c.Audit("program.delete", p.S("name"))
		return c.Go("/app/programs", "The program and its runs were deleted here. The journal of the program itself is untouched.")
	})
	a.Member("POST /app/keep", "manager", func(c *ctx) error {
		w, err := a.DB.One("SELECT * FROM workspaces WHERE id=?", c.WSID())
		if err != nil {
			return err
		}
		days, top := Row{"d": c.F("days")}.I("d"), a.PlanOf(w).Limits["days"]
		if days < 1 || days > 3650 || top >= 0 && days > top {
			if top < 0 {
				top = 3650
			}
			return userErr("Choose between 1 and %d days.", top)
		}
		if _, err := a.DB.Run("INSERT INTO prefs(workspace_id,days) VALUES(?,?) ON CONFLICT(workspace_id) DO UPDATE SET days=excluded.days", c.WSID(), days); err != nil {
			return err
		}
		c.Audit("keep", fmt.Sprint(days, " days"))
		return c.Go("/app/programs", "Saved. Older runs are removed within a minute.")
	})
}

const month30 = 30 * 86400 * 1000

func (s *service) flowRoutes() {
	a := s.a
	a.Member("GET /app/flows", "viewer", func(c *ctx) error {
		fs, err := a.DB.All("SELECT f.id,f.program_id,f.name,f.version,f.about,f.offered,p.name AS program,p.seen_at,p.revoked_at FROM flows f JOIN programs p ON p.id=f.program_id WHERE f.workspace_id=? AND f.version=(SELECT MAX(version) FROM flows g WHERE g.program_id=f.program_id AND g.name=f.name) ORDER BY f.name,f.id", c.WSID())
		if err != nil {
			return err
		}
		since := (platform.Now()*1000 - month30)
		for _, f := range fs {
			x, err := a.DB.One("SELECT COUNT(*) AS runs,COALESCE(SUM(status='failed'),0) AS failed,COALESCE(SUM(status='open'),0) AS open,COALESCE(SUM(micros),0) AS micros FROM flowruns WHERE program_id=? AND flow=? AND started_ms>?", f.I("program_id"), f.S("name"), since)
			if err != nil {
				return err
			}
			for k, v := range x {
				f[k] = v
			}
			f["runs"], f["Cost"], f["On"] = x.I("runs"), dollars(x.I("micros")), connected(f)
			f["Median"] = s.median(f.I("program_id"), f.S("name"), since)
		}
		return c.Render("flows", Row{"Title": "Workflows", "Rows": fs})
	})
	a.Member("GET /app/flows/{id}", "viewer", func(c *ctx) error {
		f, err := s.flow(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		g := readGraph(f.S("graph"))
		vs, err := a.DB.All("SELECT id,version,offered,(SELECT COUNT(*) FROM flowruns r WHERE r.program_id=f.program_id AND r.flow=f.name AND r.version=f.version AND r.status='open') AS open FROM flows f WHERE program_id=? AND name=? ORDER BY version DESC", f.I("program_id"), f.S("name"))
		if err != nil {
			return err
		}
		steps, err := a.DB.All("SELECT s.place,COUNT(*) AS n,SUM(s.tries>1) AS again,SUM(s.status='failed') AS failed,CAST(AVG(s.busy_ms) AS INTEGER) AS busy,MAX(s.busy_ms) AS slow,SUM(s.micros) AS micros FROM steps s JOIN flowruns r ON r.id=s.run_id WHERE r.program_id=? AND r.flow=? AND r.version=? AND r.started_ms>? AND s.tries>0 GROUP BY s.place ORDER BY busy DESC LIMIT 100",
			f.I("program_id"), f.S("name"), f.I("version"), platform.Now()*1000-month30)
		if err != nil {
			return err
		}
		for _, x := range steps {
			x["Busy"], x["Slow"], x["Cost"] = length(x.I("busy")), length(x.I("slow")), dollars(x.I("micros"))
		}
		runs, err := a.DB.All("SELECT * FROM flowruns WHERE program_id=? AND flow=? AND version=? ORDER BY id DESC LIMIT 12", f.I("program_id"), f.S("name"), f.I("version"))
		if err != nil {
			return err
		}
		if err := s.dress(runs); err != nil {
			return err
		}
		newest := len(vs) > 0 && vs[0].I("id") == f.I("id")
		return c.Render("flow", Row{"Title": f.S("name"), "Flow": f, "Drawing": drawGraph(g, nil), "Versions": vs, "Steps": steps, "Runs": runs, "Inputs": inputs(g.Input, "in", 0), "On": connected(f),
			"CanStart": newest && f.I("offered") == 1 && offers(f, wire.Start), "Newest": newest, "Continues": g.Continues, "Parts": explained(g)})
	})
	a.Member("POST /app/flows/{id}/start", "editor", func(c *ctx) error {
		f, err := s.flow(c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		_ = c.F("in")
		b, err := typed(readGraph(f.S("graph")).Input, c.R.PostForm)
		if err != nil {
			return err
		}
		id, err := s.askStart(c, f, b)
		if err != nil {
			return err
		}
		c.Audit("run.start", f.S("name"))
		return c.Go(fmt.Sprintf("/app/requests/%d", id), "")
	})
}

// explained lists the parts that have a description.
func explained(g pawl.Graph) []Row {
	out := []Row{}
	var add func(ps []pawl.Part)
	add = func(ps []pawl.Part) {
		for _, p := range ps {
			if p.About != "" {
				out = append(out, Row{"name": p.Name, "about": p.About})
			}
			for _, w := range p.Ways {
				add(w.Parts)
			}
		}
	}
	add(g.Parts)
	return out
}

func (s *service) median(program int64, flow string, since int64) string {
	n := s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE program_id=? AND flow=? AND started_ms>? AND status<>'open'", program, flow, since)
	if n == 0 {
		return "–"
	}
	return length(s.a.DB.Int("SELECT busy_ms FROM flowruns WHERE program_id=? AND flow=? AND started_ms>? AND status<>'open' ORDER BY busy_ms LIMIT 1 OFFSET ?", program, flow, since, n/2))
}

// ask hands a wish to a program. The program decides what becomes of it.
func (s *service) ask(c *ctx, program Row, kind string, q wire.Request, r Row) (int64, error) {
	if program.I("revoked_at") > 0 {
		return 0, userErr("The key of this program was taken back, so it cannot be reached.")
	}
	if !offers(program, kind) {
		return 0, userErr("This program does not offer that to the studio.")
	}
	b, err := json.Marshal(q)
	if err != nil {
		return 0, err
	}
	row := Row{"workspace_id": c.WSID(), "program_id": program.I("program_id"), "uid": platform.Token(8), "kind": kind, "body": s.a.Seal(string(b)), "user_id": c.UID(), "created_at": platform.Now()}
	for k, v := range r {
		row[k] = v
	}
	id, err := s.a.DB.Insert("requests", row)
	if err == nil {
		s.ring(program.I("program_id"))
	}
	return id, err
}

func (s *service) askStart(c *ctx, f Row, in json.RawMessage) (int64, error) {
	if f.I("offered") == 0 || s.a.DB.Int("SELECT MAX(version) FROM flows WHERE program_id=? AND name=?", f.I("program_id"), f.S("name")) != f.I("version") {
		return 0, userErr("The program does not offer this version any more. Start the newest one.")
	}
	if err := s.a.CheckQuota(c.WSID(), "runs"); err != nil {
		return 0, err
	}
	j := s.a.DB.Int("SELECT id FROM journals WHERE program_id=? ORDER BY seen_at DESC,id DESC LIMIT 1", f.I("program_id"))
	if j == 0 {
		return 0, userErr("This program has not connected yet.")
	}
	return s.ask(c, f, wire.Start, wire.Request{Workflow: f.S("name"), Data: in}, Row{"journal_id": j, "flow": f.S("name")})
}
