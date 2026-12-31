// Package sqlite keeps a pawl journal in a SQLite database. Several processes on
// one machine can work on the same journal. The driver is written in Go, so no C
// compiler is needed.
//
// Transactions are synchronised to the disk before they count. Do not put the
// file on a network drive: its locks are not reliable there.
package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"

	_ "modernc.org/sqlite" // the driver
)

const schema = `
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY, workflow TEXT NOT NULL, version INTEGER NOT NULL, shape TEXT NOT NULL, status TEXT NOT NULL, head TEXT NOT NULL, n INTEGER NOT NULL, last INTEGER NOT NULL DEFAULT 0, ended INTEGER NOT NULL DEFAULT 0,
 due INTEGER NOT NULL DEFAULT 0, rested INTEGER NOT NULL DEFAULT 0, pokes INTEGER NOT NULL DEFAULT 0, owner TEXT NOT NULL DEFAULT '', process TEXT NOT NULL DEFAULT '', turn INTEGER NOT NULL DEFAULT 0, beat INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS runs_due ON runs(status,due);
CREATE INDEX IF NOT EXISTS runs_workflow ON runs(workflow,status);
CREATE TABLE IF NOT EXISTS records(seq INTEGER PRIMARY KEY AUTOINCREMENT, run TEXT NOT NULL, n INTEGER NOT NULL, once TEXT, body TEXT NOT NULL, UNIQUE(run,n), UNIQUE(run,once));
CREATE TABLE IF NOT EXISTS waits(run TEXT NOT NULL, path TEXT NOT NULL, name TEXT NOT NULL, key TEXT NOT NULL, PRIMARY KEY(run,path));
CREATE INDEX IF NOT EXISTS waits_key ON waits(name,key);
CREATE TABLE IF NOT EXISTS events(n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, name TEXT NOT NULL, key TEXT NOT NULL, body TEXT NOT NULL, taken TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS events_key ON events(name,key) WHERE taken='';
CREATE TABLE IF NOT EXISTS marks(reader TEXT PRIMARY KEY, seq INTEGER NOT NULL);`

const never = math.MaxInt64

type journal struct {
	db      *sql.DB
	id      string
	path    string
	process string
	lock    *os.File

	mu     sync.Mutex
	seen   map[string]sight // leases of others: when their beat was seen for the first time
	beaten map[string]time.Time
}

type sight struct {
	turn, beat int64
	at         time.Time
}

// Open opens or creates a journal.
func Open(path string) (pawl.Journal, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// the file is made first, so that nobody else can read it
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	j := &journal{db: db, path: path, process: rand.Text(), seen: map[string]sight{}, beaten: map[string]time.Time{}}
	if err := j.open(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return j, nil
}

func (j *journal) open() error {
	err := j.tx(context.Background(), func(t *sql.Tx) error {
		if _, err := t.Exec(schema); err != nil {
			return err
		}
		if _, err := t.Exec("INSERT INTO meta(k,v) VALUES('id',?) ON CONFLICT(k) DO NOTHING", rand.Text()); err != nil {
			return err
		}
		return t.QueryRow("SELECT v FROM meta WHERE k='id'").Scan(&j.id)
	})
	if err != nil {
		return fmt.Errorf("pawl: %s cannot be opened: %w", j.path, err)
	}
	if j.lock, err = os.OpenFile(j.owner(j.process), os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return err
	}
	return hold(j.lock)
}

// owner is a file that a living process keeps locked. The lock goes with the process, however it ends.
func (j *journal) owner(process string) string { return j.path + "-process-" + process }

func (j *journal) tx(ctx context.Context, f func(*sql.Tx) error) error {
	t, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = t.Rollback() }()
	if err := f(t); err != nil {
		return err
	}
	return t.Commit()
}

func (j *journal) ID() string { return j.id }

type querier interface {
	QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row
}

func head(ctx context.Context, q querier, id string) (pawl.Run, error) {
	var r pawl.Run
	var b []byte
	err := q.QueryRowContext(ctx, "SELECT head FROM runs WHERE id=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return r, pawl.ErrNoRun
	}
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}

// add writes records and what follows from them.
func add(ctx context.Context, t *sql.Tx, run string, recs []pawl.Record) error {
	r, err := head(ctx, t, run)
	if err != nil {
		return err
	}
	var n int
	if err := t.QueryRowContext(ctx, "SELECT n FROM runs WHERE id=?", run).Scan(&n); err != nil {
		return err
	}
	last := int64(0)
	for _, rec := range recs {
		n++
		rec.Run, rec.N, rec.Seq = run, n, 0
		var once any
		if rec.Once != "" {
			var there int
			if err := t.QueryRowContext(ctx, "SELECT COUNT(*) FROM records WHERE run=? AND once=?", run, rec.Once).Scan(&there); err != nil {
				return err
			}
			if there > 0 {
				return pawl.ErrTaken
			}
			once = rec.Once
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		res, err := t.ExecContext(ctx, "INSERT INTO records(run,n,once,body) VALUES(?,?,?,?)", run, n, once, string(b))
		if err != nil {
			return err
		}
		if last, err = res.LastInsertId(); err != nil {
			return err
		}
		r.Advance(rec)
		if rec.Kind == pawl.WaitStarted && rec.Wait != nil && rec.Wait.For == "event" {
			if _, err := t.ExecContext(ctx, "INSERT INTO waits(run,path,name,key) VALUES(?,?,?,?) ON CONFLICT(run,path) DO UPDATE SET name=excluded.name,key=excluded.key", run, rec.Path, rec.Wait.Event, rec.Wait.Key); err != nil {
				return err
			}
		}
		if rec.Kind == pawl.WaitOver {
			if _, err := t.ExecContext(ctx, "DELETE FROM waits WHERE run=? AND path=?", run, rec.Path); err != nil {
				return err
			}
		}
	}
	ended := int64(0)
	if r.Status != pawl.Open {
		ended = r.Ended.UnixMilli()
		if _, err := t.ExecContext(ctx, "DELETE FROM waits WHERE run=?", run); err != nil {
			return err
		}
	}
	h, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = t.ExecContext(ctx, "UPDATE runs SET n=?,last=?,status=?,head=?,ended=? WHERE id=?", n, last, string(r.Status), string(h), ended, run)
	return err
}

func (j *journal) Create(ctx context.Context, r pawl.Run, recs []pawl.Record) (have pawl.Run, fresh bool, err error) {
	err = j.tx(ctx, func(t *sql.Tx) error {
		have, err = head(ctx, t, r.ID)
		if err == nil || !errors.Is(err, pawl.ErrNoRun) {
			return err
		}
		h, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := t.ExecContext(ctx, "INSERT INTO runs(id,workflow,version,shape,status,head,n) VALUES(?,?,?,?,?,?,0)", r.ID, r.Workflow, r.Version, r.Shape, string(r.Status), string(h)); err != nil {
			return err
		}
		have, fresh = r, true
		return add(ctx, t, r.ID, recs)
	})
	return have, fresh && err == nil, err
}

func (j *journal) Get(ctx context.Context, id string) (pawl.Run, error) { return head(ctx, j.db, id) }

func (j *journal) List(ctx context.Context, f pawl.Filter) ([]pawl.Run, error) {
	if f.Limit <= 0 {
		f.Limit = 100
	}
	rows, err := j.db.QueryContext(ctx, "SELECT head FROM runs WHERE (?1='' OR workflow=?1) AND (?2='' OR status=?2) ORDER BY rowid DESC LIMIT ?3", f.Workflow, string(f.Status), f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []pawl.Run{}
	for rows.Next() {
		var b []byte
		var r pawl.Run
		if err := errors.Join(rows.Scan(&b), json.Unmarshal(b, &r)); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (j *journal) records(ctx context.Context, q string, a ...any) ([]pawl.Record, error) {
	rows, err := j.db.QueryContext(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []pawl.Record{}
	for rows.Next() {
		var b []byte
		var seq int64
		var r pawl.Record
		if err := rows.Scan(&seq, &b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		r.Seq = seq
		out = append(out, r)
	}
	return out, rows.Err()
}

func (j *journal) Records(ctx context.Context, run string, after int) ([]pawl.Record, error) {
	recs, err := j.records(ctx, "SELECT seq,body FROM records WHERE run=? AND n>? ORDER BY n", run, after)
	if err == nil && len(recs) == 0 {
		_, err = j.Get(ctx, run)
	}
	return recs, err
}

func (j *journal) Since(ctx context.Context, after int64, n int) ([]pawl.Record, error) {
	return j.records(ctx, "SELECT seq,body FROM records WHERE seq>? ORDER BY seq LIMIT ?", after, n)
}

func (j *journal) Claim(ctx context.Context, w pawl.Worker) (pawl.Lease, bool, error) {
	if len(w.Codes) == 0 {
		return pawl.Lease{}, false, nil
	}
	now := w.Now.UnixMilli()
	where, args := []string{}, []any{now, now + 2000}
	for _, c := range w.Codes {
		s := "workflow=? AND version=?"
		args = append(args, c.Workflow, c.Version)
		if c.Shape != "" {
			s += " AND shape=?"
			args = append(args, c.Shape)
		}
		where = append(where, "("+s+")")
	}
	// a clock that was set back would make a run sleep too long, so it is looked at again
	rows, err := j.db.QueryContext(ctx, "SELECT id,owner,process,turn,beat FROM runs WHERE status='open' AND (due<=? OR rested>? OR owner<>'') AND ("+strings.Join(where, " OR ")+") ORDER BY owner<>'',due LIMIT 200", args...)
	if err != nil {
		return pawl.Lease{}, false, err
	}
	type found struct {
		id, owner, process string
		turn, beat         int64
	}
	all := []found{}
	for rows.Next() {
		var f found
		if err := rows.Scan(&f.id, &f.owner, &f.process, &f.turn, &f.beat); err != nil {
			_ = rows.Close()
			return pawl.Lease{}, false, err
		}
		all = append(all, f)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return pawl.Lease{}, false, err
	}
	dead := map[string]bool{}
	for _, f := range all {
		if f.owner != "" {
			gone, known := dead[f.process]
			if !known {
				gone = f.process != j.process && j.gone(f.process)
				dead[f.process] = gone
			}
			if !gone && !j.silent(f.id, f.turn, f.beat, w.Silent) {
				continue
			}
		}
		l := pawl.Lease{Worker: w.ID, Turn: f.turn + 1}
		won := false
		err := j.tx(ctx, func(t *sql.Tx) error {
			res, err := t.ExecContext(ctx, "UPDATE runs SET owner=?,process=?,turn=turn+1,beat=0 WHERE id=? AND owner=? AND turn=? AND beat=? AND status='open'", w.ID, j.process, f.id, f.owner, f.turn, f.beat)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			won = true
			if l.Run, err = head(ctx, t, f.id); err != nil {
				return err
			}
			return t.QueryRowContext(ctx, "SELECT pokes FROM runs WHERE id=?", f.id).Scan(&l.Pokes)
		})
		if err != nil {
			return pawl.Lease{}, false, err
		}
		if won {
			j.mu.Lock()
			delete(j.seen, f.id)
			j.beaten[f.id] = time.Now()
			j.mu.Unlock()
			return l, true, nil
		}
	}
	return pawl.Lease{}, false, nil
}

// gone reports whether a process has ended, which its lock tells at once.
func (j *journal) gone(process string) bool {
	path := j.owner(process)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	defer f.Close()
	if !free(f) {
		return false
	}
	_ = os.Remove(path)
	return true
}

// silent reports whether a lease has shown no sign of life for a time, measured
// here and not with the clock of the wall.
func (j *journal) silent(run string, turn, beat int64, limit time.Duration) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	s, ok := j.seen[run]
	if !ok || s.turn != turn || s.beat != beat {
		j.seen[run] = sight{turn, beat, time.Now()}
		return false
	}
	return time.Since(s.at) >= limit
}

func (j *journal) Renew(ctx context.Context, l pawl.Lease) (int64, error) {
	j.mu.Lock()
	quiet := time.Since(j.beaten[l.Run.ID]) < 1500*time.Millisecond
	j.mu.Unlock()
	var pokes int64
	if !quiet {
		res, err := j.db.ExecContext(ctx, "UPDATE runs SET beat=beat+1 WHERE id=? AND owner=? AND turn=?", l.Run.ID, l.Worker, l.Turn)
		if err != nil {
			return 0, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return 0, errors.Join(err, pawl.ErrLeaseLost)
		}
		j.mu.Lock()
		j.beaten[l.Run.ID] = time.Now()
		j.mu.Unlock()
	}
	err := j.db.QueryRowContext(ctx, "SELECT pokes FROM runs WHERE id=? AND owner=? AND turn=?", l.Run.ID, l.Worker, l.Turn).Scan(&pokes)
	if errors.Is(err, sql.ErrNoRows) {
		err = pawl.ErrLeaseLost
	}
	return pokes, err
}

func (j *journal) Release(ctx context.Context, l pawl.Lease, r pawl.Rest) error {
	due := int64(never)
	if !r.Until.IsZero() {
		due = r.Until.UnixMilli()
		if r.Until.After(time.UnixMilli(due)) {
			due++ // never a moment too early
		}
	}
	res, err := j.db.ExecContext(ctx, "UPDATE runs SET owner='',process='',rested=?,due=CASE WHEN pokes<>? THEN 0 ELSE ? END WHERE id=? AND owner=? AND turn=?", r.Now.UnixMilli(), r.Pokes, due, l.Run.ID, l.Worker, l.Turn)
	if err != nil {
		return err
	}
	j.mu.Lock()
	delete(j.beaten, l.Run.ID)
	j.mu.Unlock()
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, pawl.ErrLeaseLost)
	}
	return nil
}

func leased(ctx context.Context, t *sql.Tx, l pawl.Lease) error {
	var n int
	if err := t.QueryRowContext(ctx, "SELECT COUNT(*) FROM runs WHERE id=? AND owner=? AND turn=?", l.Run.ID, l.Worker, l.Turn).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return pawl.ErrLeaseLost
	}
	return nil
}

func (j *journal) Append(ctx context.Context, l pawl.Lease, recs ...pawl.Record) error {
	return j.tx(ctx, func(t *sql.Tx) error {
		if err := leased(ctx, t, l); err != nil {
			return err
		}
		return add(ctx, t, l.Run.ID, recs)
	})
}

func (j *journal) Post(ctx context.Context, run string, rec pawl.Record) error {
	return j.tx(ctx, func(t *sql.Tx) error {
		r, err := head(ctx, t, run)
		if err != nil {
			return err
		}
		if r.Status != pawl.Open {
			return pawl.ErrEnded
		}
		if err := add(ctx, t, run, []pawl.Record{rec}); err != nil {
			return err
		}
		_, err = t.ExecContext(ctx, "UPDATE runs SET pokes=pokes+1,due=0 WHERE id=?", run)
		return err
	})
}

func (j *journal) Send(ctx context.Context, ev pawl.Event) (fresh bool, err error) {
	b, err := json.Marshal(ev)
	if err != nil {
		return false, err
	}
	err = j.tx(ctx, func(t *sql.Tx) error {
		res, err := t.ExecContext(ctx, "INSERT INTO events(id,name,key,body) VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING", ev.ID, ev.Name, ev.Key, string(b))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		fresh = true
		_, err = t.ExecContext(ctx, "UPDATE runs SET pokes=pokes+1,due=0 WHERE status='open' AND id IN (SELECT run FROM waits WHERE name=? AND key=?)", ev.Name, ev.Key)
		return err
	})
	return fresh && err == nil, err
}

func (j *journal) Take(ctx context.Context, l pawl.Lease, name, key string, rec func(pawl.Event) pawl.Record) (ok bool, err error) {
	err = j.tx(ctx, func(t *sql.Tx) error {
		if err := leased(ctx, t, l); err != nil {
			return err
		}
		var n int64
		var b []byte
		var ev pawl.Event
		err := t.QueryRowContext(ctx, "SELECT n,body FROM events WHERE name=? AND key=? AND taken='' ORDER BY n LIMIT 1", name, key).Scan(&n, &b)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err = errors.Join(err, json.Unmarshal(b, &ev)); err != nil {
			return err
		}
		if _, err := t.ExecContext(ctx, "UPDATE events SET taken=? WHERE n=?", l.Run.ID, n); err != nil {
			return err
		}
		ok = true
		return add(ctx, t, l.Run.ID, []pawl.Record{rec(ev)})
	})
	return ok && err == nil, err
}

func (j *journal) Mark(ctx context.Context, reader string, seq int64) error {
	_, err := j.db.ExecContext(ctx, "INSERT INTO marks(reader,seq) VALUES(?,?) ON CONFLICT(reader) DO UPDATE SET seq=excluded.seq", reader, seq)
	return err
}

func (j *journal) Marked(ctx context.Context, reader string) (int64, error) {
	var n int64
	err := j.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq),0) FROM marks WHERE reader=?", reader).Scan(&n)
	return n, err
}

func (j *journal) Prune(ctx context.Context, before time.Time) (int, error) {
	n := int64(0)
	err := j.tx(ctx, func(t *sql.Tx) error {
		const gone = "(SELECT id FROM runs WHERE status<>'open' AND ended<?1 AND last<=COALESCE((SELECT MIN(seq) FROM marks),9223372036854775807))"
		ms := before.UnixMilli()
		// the ID of an event is kept, so that a late copy is still recognised
		if _, err := t.ExecContext(ctx, "UPDATE events SET body='{}' WHERE taken IN "+gone, ms); err != nil {
			return err
		}
		if _, err := t.ExecContext(ctx, "DELETE FROM records WHERE run IN "+gone, ms); err != nil {
			return err
		}
		res, err := t.ExecContext(ctx, "DELETE FROM runs WHERE id IN "+gone, ms)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	return int(n), err
}

func (j *journal) Close() error {
	if j.lock == nil {
		return nil
	}
	err := errors.Join(j.db.Close(), os.Remove(j.lock.Name()), j.lock.Close())
	j.lock = nil
	return err
}
