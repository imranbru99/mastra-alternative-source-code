// Package app contains the studio: programs that connect, their workflows and
// runs, questions, alarms and what people ask the programs for.
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
)

type (
	// Row is a database record.
	Row = platform.Row
	ctx = platform.Ctx
)

func userErr(f string, a ...any) error { return platform.UserError(fmt.Sprintf(f, a...)) }

const schemaSQL = `
CREATE TABLE IF NOT EXISTS programs(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, name TEXT NOT NULL, key_id TEXT NOT NULL UNIQUE, secret TEXT NOT NULL, host TEXT NOT NULL DEFAULT '', offers TEXT NOT NULL DEFAULT '', created_by INTEGER NOT NULL, created_at INTEGER NOT NULL, seen_at INTEGER NOT NULL DEFAULT 0, up_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0, held TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS ix_programs ON programs(workspace_id);
CREATE TABLE IF NOT EXISTS journals(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, program_id INTEGER NOT NULL REFERENCES programs(id) ON DELETE CASCADE, journal TEXT NOT NULL, cursor INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, UNIQUE(program_id,journal));
CREATE TABLE IF NOT EXISTS flows(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, program_id INTEGER NOT NULL REFERENCES programs(id) ON DELETE CASCADE, name TEXT NOT NULL, version INTEGER NOT NULL, about TEXT NOT NULL DEFAULT '', graph TEXT NOT NULL, offered INTEGER NOT NULL DEFAULT 1, seen_at INTEGER NOT NULL, UNIQUE(program_id,name,version));
CREATE INDEX IF NOT EXISTS ix_flows ON flows(workspace_id);
CREATE TABLE IF NOT EXISTS flowruns(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, program_id INTEGER NOT NULL REFERENCES programs(id) ON DELETE CASCADE, journal_id INTEGER NOT NULL REFERENCES journals(id) ON DELETE CASCADE, run TEXT NOT NULL, flow TEXT NOT NULL, version INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'open', state TEXT NOT NULL DEFAULT 'working',
 started_ms INTEGER NOT NULL, ended_ms INTEGER NOT NULL DEFAULT 0, moved_at INTEGER NOT NULL, busy_ms INTEGER NOT NULL DEFAULT 0, records INTEGER NOT NULL DEFAULT 0, micros INTEGER NOT NULL DEFAULT 0, tokens INTEGER NOT NULL DEFAULT 0, asked INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', error_path TEXT NOT NULL DEFAULT '', from_run TEXT NOT NULL DEFAULT '', from_path TEXT NOT NULL DEFAULT '', by_name TEXT NOT NULL DEFAULT '', explained TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, UNIQUE(journal_id,run));
CREATE INDEX IF NOT EXISTS ix_flowruns ON flowruns(workspace_id,id);
CREATE INDEX IF NOT EXISTS ix_flowruns_flow ON flowruns(program_id,flow,id);
CREATE INDEX IF NOT EXISTS ix_flowruns_open ON flowruns(status,moved_at);
CREATE TABLE IF NOT EXISTS marks(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, run_id INTEGER NOT NULL REFERENCES flowruns(id) ON DELETE CASCADE, n INTEGER NOT NULL, body TEXT NOT NULL, UNIQUE(run_id,n));
CREATE TABLE IF NOT EXISTS steps(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, run_id INTEGER NOT NULL REFERENCES flowruns(id) ON DELETE CASCADE, path TEXT NOT NULL, place TEXT NOT NULL, status TEXT NOT NULL, until_ms INTEGER NOT NULL DEFAULT 0, begun_ms INTEGER NOT NULL DEFAULT 0, busy_ms INTEGER NOT NULL DEFAULT 0, tries INTEGER NOT NULL DEFAULT 0, micros INTEGER NOT NULL DEFAULT 0, UNIQUE(run_id,path));
CREATE TABLE IF NOT EXISTS asks(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, run_id INTEGER NOT NULL REFERENCES flowruns(id) ON DELETE CASCADE, path TEXT NOT NULL, kind TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '', form TEXT NOT NULL DEFAULT '', manager INTEGER NOT NULL DEFAULT 0, call TEXT NOT NULL DEFAULT '', until_at INTEGER NOT NULL DEFAULT 0, open INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_asks ON asks(workspace_id,open);
CREATE INDEX IF NOT EXISTS ix_asks_run ON asks(run_id,path);
CREATE TABLE IF NOT EXISTS requests(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, program_id INTEGER NOT NULL REFERENCES programs(id) ON DELETE CASCADE, journal_id INTEGER NOT NULL REFERENCES journals(id) ON DELETE CASCADE, uid TEXT NOT NULL UNIQUE, kind TEXT NOT NULL, flow TEXT NOT NULL DEFAULT '', run_id INTEGER NOT NULL DEFAULT 0, ask_id INTEGER NOT NULL DEFAULT 0, path TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '', user_id INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'new', reply TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, sent_at INTEGER NOT NULL DEFAULT 0, done_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ix_requests ON requests(program_id,status);
CREATE INDEX IF NOT EXISTS ix_requests_run ON requests(run_id);
CREATE TABLE IF NOT EXISTS alarms(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE, rule_id INTEGER NOT NULL, run_id INTEGER NOT NULL REFERENCES flowruns(id) ON DELETE CASCADE, kind TEXT NOT NULL, body TEXT NOT NULL, created_at INTEGER NOT NULL, seen_by INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, UNIQUE(rule_id,run_id));
CREATE INDEX IF NOT EXISTS ix_alarms ON alarms(workspace_id,id);
CREATE TABLE IF NOT EXISTS prefs(workspace_id INTEGER PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE, days INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS nonces(nonce TEXT PRIMARY KEY, at INTEGER NOT NULL);
CREATE VIRTUAL TABLE IF NOT EXISTS found USING fts5(body, run_id UNINDEXED, workspace_id UNINDEXED, tokenize='trigram');
INSERT INTO found(found,rank) VALUES('secure-delete',1);
`

type service struct {
	a  *platform.App
	bg context.Context

	mu    sync.Mutex
	bells map[int64]chan struct{} // a program that listens is woken when there is a request
}

// Setup adds the studio to the platform.
func Setup(bg context.Context, a *platform.App) error {
	if _, err := a.DB.Exec(schemaSQL); err != nil {
		return err
	}
	s := &service{a: a, bg: bg, bells: map[int64]chan struct{}{}}
	for _, r := range resources() {
		if err := a.AddResource(r); err != nil {
			return err
		}
	}
	a.Dashboard = s.dashboard
	a.Starter = s.starter
	s.linkRoutes()
	s.programRoutes()
	s.flowRoutes()
	s.runRoutes()
	s.askRoutes()
	s.alarmRoutes()
	s.apiRoutes()
	a.Every(bg, 15*time.Second, func(context.Context) { s.lookForTrouble() })
	a.Every(bg, time.Minute, func(context.Context) { s.tidy() })
	if a.Cfg.Demo {
		go s.runExample(bg)
	}
	return nil
}

func (s *service) starter(ws, owner int64) error {
	_, err := s.a.DB.Insert("alarm_rules", Row{"workspace_id": ws, "created_by": owner, "created_at": platform.Now(), "name": "Every failed run", "kind": "failed", "who": "editor", "active": 1})
	return err
}

type tx struct{ *sql.Tx }

func (t tx) All(q string, args ...any) ([]Row, error) {
	rows, err := t.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := Row{}
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				r[c] = string(b)
			} else {
				r[c] = vals[i]
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (t tx) One(q string, args ...any) (Row, error) {
	rs, err := t.All(q, args...)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return rs[0], nil
}

func (t tx) Run(q string, args ...any) (int64, error) {
	r, err := t.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

func (t tx) Insert(table string, r Row) (int64, error) {
	cols, marks, args := []string{}, []string{}, []any{}
	for k, v := range r {
		cols, marks, args = append(cols, k), append(marks, "?"), append(args, v)
	}
	res, err := t.Exec("INSERT INTO "+table+"("+strings.Join(cols, ",")+") VALUES("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *service) tx(f func(tx) error) error {
	t, err := s.a.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = t.Rollback() }()
	if err := f(tx{t}); err != nil {
		return err
	}
	return t.Commit()
}

func got(r Row, err error) (Row, error) {
	if err == nil && r == nil {
		err = platform.ErrNotFound
	}
	return r, err
}

func (s *service) program(ws, id int64) (Row, error) {
	return got(s.a.DB.One("SELECT * FROM programs WHERE id=? AND workspace_id=?", id, ws))
}

func (s *service) flow(ws, id int64) (Row, error) {
	return got(s.a.DB.One("SELECT f.*,p.name AS program,p.seen_at AS alive,p.offers,p.revoked_at FROM flows f JOIN programs p ON p.id=f.program_id WHERE f.id=? AND f.workspace_id=?", id, ws))
}

func (s *service) run(ws, id int64) (Row, error) {
	return got(s.a.DB.One("SELECT r.*,p.name AS program,p.seen_at AS alive,p.offers,p.revoked_at FROM flowruns r JOIN programs p ON p.id=r.program_id WHERE r.id=? AND r.workspace_id=?", id, ws))
}

// alive is how long a program counts as connected after its last sign of life.
const alive = 40

func connected(r Row) bool {
	return r.I("revoked_at") == 0 && platform.Now()-max(r.I("alive"), r.I("seen_at")*b2i(r["alive"] == nil)) < alive
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func offers(r Row, kind string) bool {
	return r.I("revoked_at") == 0 && slices.Contains(strings.Split(r.S("offers"), ","), kind)
}

func (s *service) moved(ws, run int64) {
	s.a.Hub.Publish(fmt.Sprintf("ws:%d", ws), "moved", Row{"run": run})
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

func runHref(id int64) string { return fmt.Sprintf("/app/history/%d", id) }

// short cuts a text from a program to n characters and takes out what cannot be shown.
func short(s string, n int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return platform.Trunc(n, s)
}

// person takes the number of the request out of a name.
func person(s string) string {
	if i := strings.LastIndex(s, " (studio "); i >= 0 {
		return s[:i]
	}
	return s
}

func asUser(err error) bool { _, ok := errors.AsType[platform.UserError](err); return ok }
