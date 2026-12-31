package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/sqlite"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/studio"
	"github.com/imranbru99/mastra-alternative-source-code/web"
)

// bench is a studio with a workspace, on an address that stays the same when the studio is restarted.
type bench struct {
	t       *testing.T
	dir     string
	addr    string
	s       *service
	ws, ann int64
	program int64
	key     string
	line    func(next http.Handler, w http.ResponseWriter, r *http.Request) // disturbs the connection
	mu      sync.Mutex
	stop    func()
}

func newBench(t *testing.T) *bench {
	t.Helper()
	b := &bench{t: t, dir: t.TempDir()}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.addr = l.Addr().String()
	b.open(l)
	t.Cleanup(func() { b.close() })
	a := b.s.a
	if b.ann, err = a.CreateUser("Ann Archer", "ann@example.com", "long-enough-pass", "user"); err != nil {
		t.Fatal(err)
	}
	if b.ws, err = a.CreateWorkspace("Ann's team", b.ann); err != nil {
		t.Fatal(err)
	}
	id, k, err := b.s.addProgram(b.ws, b.ann, "worker")
	if err != nil {
		t.Fatal(err)
	}
	b.program, b.key = id, k.String()
	return b
}

func (b *bench) open(l net.Listener) {
	b.t.Helper()
	a, err := platform.New(platform.Config{Addr: b.addr, BaseURL: "http://" + b.addr, DataDir: b.dir, Secret: strings.Repeat("s", 32)}, Brand, web.FS)
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := Setup(ctx, a); err != nil {
		b.t.Fatal(err)
	}
	// Setup made its own service. This one shares the database, and the bells are not needed in tests.
	b.s = &service{a: a, bg: ctx, bells: map[int64]chan struct{}{}}
	h := a.Handler()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		f := b.line
		b.mu.Unlock()
		if f != nil && strings.HasPrefix(r.URL.Path, "/link/") {
			f(h, w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	b.stop = func() { cancel(); srv.CloseClientConnections(); srv.Close(); _ = a.DB.Close() }
}

func (b *bench) close() {
	if b.stop != nil {
		b.stop()
		b.stop = nil
	}
}

func (b *bench) reopen() {
	b.t.Helper()
	var l net.Listener
	b.until("the address is free again", func() (ok bool) {
		var err error
		l, err = net.Listen("tcp", b.addr)
		return err == nil
	})
	b.open(l)
}

func (b *bench) disturb(f func(next http.Handler, w http.ResponseWriter, r *http.Request)) {
	b.mu.Lock()
	b.line = f
	b.mu.Unlock()
}

func (b *bench) until(what string, f func() bool) {
	b.t.Helper()
	for end := time.Now().Add(20 * time.Second); !f(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatal("this did not happen: " + what)
		}
	}
}

// engine starts a program with a journal.
func (b *bench) engine(j pawl.Journal, ws ...pawl.Definition) (*pawl.Engine, func()) {
	b.t.Helper()
	e := pawl.New(j, pawl.Options{Poll: 5 * time.Millisecond, Name: "worker"})
	if err := e.Add(ws...); err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.Work(ctx); close(done) }()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	b.t.Cleanup(stop)
	return e, stop
}

func (b *bench) link(e *pawl.Engine, change func(*studio.Options)) (*studio.Link, func() error) {
	b.t.Helper()
	o := studio.Options{URL: "http://" + b.addr, Key: b.key, Retry: 100 * time.Millisecond}
	if change != nil {
		change(&o)
	}
	l, err := studio.Connect(e, o)
	if err != nil {
		b.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	stop := sync.OnceValue(func() error { cancel(); return <-done })
	b.t.Cleanup(func() { _ = stop() })
	return l, stop
}

// same checks that the studio has exactly what is in the journal.
func (b *bench) same(j pawl.Journal) {
	b.t.Helper()
	all, err := j.Since(context.Background(), 0, 1_000_000)
	if err != nil || len(all) == 0 {
		b.t.Fatal(len(all), err)
	}
	b.until("everything is delivered", func() bool {
		return b.s.a.DB.Int("SELECT COALESCE(MAX(cursor),0) FROM journals WHERE journal=?", j.ID()) == all[len(all)-1].Seq
	})
	rs, err := b.s.a.DB.All("SELECT m.body FROM marks m JOIN flowruns r ON r.id=m.run_id JOIN journals j ON j.id=r.journal_id WHERE j.journal=? ORDER BY m.id", j.ID())
	if err != nil || len(rs) != len(all) {
		b.t.Fatalf("the studio has %d records and the journal %d, %v", len(rs), len(all), err)
	}
	for i, r := range rs {
		var x pawl.Record
		if err := json.Unmarshal([]byte(r.S("body")), &x); err != nil || x.Seq != all[i].Seq || x.Kind != all[i].Kind || x.Run != all[i].Run {
			b.t.Fatalf("record %d is %v and should be %v", i, x.Seq, all[i].Seq)
		}
	}
}

func count() pawl.Workflow[int, int] {
	step := func(name string) pawl.Flow[int, int] {
		return pawl.Step(name, func(_ *pawl.Ctx, n int) (int, error) { return n + 1, nil })
	}
	return pawl.Define("count", 1, "Counts", step("one").Then(step("two")).Then(step("three")))
}

func runAll[I, O any](b *bench, e *pawl.Engine, w pawl.Workflow[I, O], in ...I) (ids []string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 30*time.Second)
	defer cancel()
	for _, x := range in {
		id, err := w.Start(ctx, e, x)
		if err != nil {
			b.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		if _, err := w.Wait(ctx, e, id); err != nil && !errors.Is(err, pawl.ErrFailed) {
			b.t.Fatal(err)
		}
	}
	return ids
}

func numbers(n int) []int { return make([]int, n) }

func TestTroubledLine(t *testing.T) {
	b := newBench(t)
	var n, replays atomic.Int64
	b.disturb(func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == wire.WaitPath {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		again := func() *http.Request {
			q := r.Clone(r.Context())
			q.Body = io.NopCloser(bytes.NewReader(body))
			return q
		}
		switch x := n.Add(1); {
		case x%5 == 1: // the request gets lost
			panic(http.ErrAbortHandler)
		case x%5 == 2: // it arrives, and the answer gets lost
			next.ServeHTTP(httptest.NewRecorder(), again())
			panic(http.ErrAbortHandler)
		case x%5 == 3: // it arrives twice
			next.ServeHTTP(w, again())
			second := httptest.NewRecorder()
			next.ServeHTTP(second, again())
			if !strings.Contains(second.Body.String(), `"code":"replay"`) {
				t.Errorf("a repeated delivery got %s", second.Body)
			}
			replays.Add(1)
		default:
			next.ServeHTTP(w, again())
		}
	})
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	b.link(e, nil)
	for range 8 {
		runAll(b, e, w, numbers(4)...)
	}
	b.same(j)
	if replays.Load() == 0 {
		t.Error("the line was not disturbed")
	}
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE status='done'"); n != 32 {
		t.Fatal(n)
	}
	if n := b.s.a.DB.Int("SELECT COALESCE(SUM(n),0) FROM usage WHERE metric='runs' AND workspace_id=?", b.ws); n != 32 {
		t.Fatalf("%d runs are counted for the plan", n)
	}
}

func TestStudioAway(t *testing.T) {
	b := newBench(t)
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	l, _ := b.link(e, nil)
	runAll(b, e, w, numbers(3)...)
	b.same(j)
	b.close()
	b.until("the link notices", func() bool { return !l.Status().Connected })
	runAll(b, e, w, numbers(40)...) // the program does not care
	b.reopen()
	b.same(j)
	b.until("the link is back", func() bool { return l.Status().Connected })
}

func TestTwoProcessesOneJournal(t *testing.T) {
	b := newBench(t)
	path := filepath.Join(t.TempDir(), "j.db")
	w := count()
	var last pawl.Journal
	for range 2 {
		j, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		e, _ := b.engine(j, w)
		b.link(e, nil)
		runAll(b, e, w, numbers(15)...)
		last = j
	}
	b.same(last)
}

func TestRestoredJournal(t *testing.T) {
	b := newBench(t)
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	_, stop := b.link(e, nil)
	runAll(b, e, w, 1)
	b.same(j)
	_ = stop()
	// the studio has more than the journal: a copy from yesterday was restored
	b.s.a.DB.Run("UPDATE journals SET cursor=cursor+1000")
	e.Journal().Mark(t.Context(), "studio http://"+b.addr, 0)
	l, _ := studio.Connect(e, studio.Options{URL: "http://" + b.addr, Key: b.key})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := l.Run(ctx); !errors.Is(err, studio.ErrOldJournal) {
		t.Fatal(err)
	}
}

func (b *bench) post(k wire.Key, path string, in any, change func(q *http.Request, body *[]byte)) (int, wire.Back) {
	b.t.Helper()
	body, _ := json.Marshal(in)
	q, _ := http.NewRequest("POST", "http://"+b.addr+path, nil)
	at, nonce := strconv.FormatInt(time.Now().UnixMilli(), 10), platform.Token(12)
	q.Header.Set(wire.HeadKey, k.ID)
	q.Header.Set(wire.HeadTime, at)
	q.Header.Set(wire.HeadNonce, nonce)
	q.Header.Set(wire.HeadSign, wire.SignRequest(k.Secret, path, at, nonce, body))
	if change != nil {
		change(q, &body)
	}
	q.Body = io.NopCloser(bytes.NewReader(body))
	res, err := http.DefaultClient.Do(q)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var back wire.Back
	_ = json.Unmarshal(raw, &back)
	if res.StatusCode != 401 && !wire.Same(res.Header.Get(wire.HeadSign), wire.SignBack(k.Secret, q.Header.Get(wire.HeadNonce), res.StatusCode, raw)) {
		b.t.Error("the answer is not signed")
	}
	return res.StatusCode, back
}

func rec(seq int64, n int, kind pawl.Kind) pawl.Record {
	return pawl.Record{Seq: seq, Run: "r", N: n, Kind: kind, At: time.Now(), Workflow: "w", Version: 1}
}

func TestForgedDeliveries(t *testing.T) {
	b := newBench(t)
	k, _ := wire.ParseKey(b.key)
	hello := wire.Hello{Protocol: 1, Journal: "j", Offers: []string{"start", "format the disk"}}
	bad := wire.Key{ID: k.ID, Secret: strings.Repeat("0", 64)}
	for name, code := range map[string]int{
		"another secret": first(b.post(bad, wire.HelloPath, hello, nil)),
		"unknown key":    first(b.post(wire.Key{ID: "0000000000000000", Secret: k.Secret}, wire.HelloPath, hello, nil)),
		"changed body":   first(b.post(k, wire.HelloPath, hello, func(_ *http.Request, body *[]byte) { *body = bytes.Replace(*body, []byte("format"), []byte("wipe"), 1) })),
		"another path":   first(b.post(k, wire.HelloPath, hello, func(q *http.Request, _ *[]byte) { q.URL.Path = wire.WaitPath })),
		"changed time":   first(b.post(k, wire.HelloPath, hello, func(q *http.Request, _ *[]byte) { q.Header.Set(wire.HeadTime, "1") })),
		"no headers":     first(b.post(k, wire.HelloPath, hello, func(q *http.Request, _ *[]byte) { q.Header = http.Header{} })),
	} {
		if code != 401 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if b.s.a.DB.Int("SELECT COUNT(*) FROM journals") != 0 {
		t.Fatal("a forged request had an effect")
	}
	// a correct signature with an old time gets the time of the studio
	_, back := b.post(k, wire.HelloPath, hello, func(q *http.Request, body *[]byte) {
		at := strconv.FormatInt(time.Now().Add(-6*time.Minute).UnixMilli(), 10)
		q.Header.Set(wire.HeadTime, at)
		q.Header.Set(wire.HeadSign, wire.SignRequest(k.Secret, wire.HelloPath, at, q.Header.Get(wire.HeadNonce), *body))
	})
	if back.Code != wire.CodeClock || time.Since(back.Now).Abs() > time.Minute {
		t.Fatal(back)
	}
	if _, back = b.post(k, wire.RecordsPath, wire.Batch{Journal: "j"}, nil); back.Code != wire.CodeForm {
		t.Fatal("records without a hello", back)
	}
	b.post(k, wire.HelloPath, hello, nil)
	if o := b.s.a.DB.Int("SELECT COUNT(*) FROM programs WHERE offers='start'"); o != 1 {
		t.Fatal("an unknown kind was taken over")
	}
	send := func(after int64, rs ...pawl.Record) wire.Back {
		_, back := b.post(k, wire.RecordsPath, wire.Batch{Journal: "j", After: after, Records: rs}, nil)
		return back
	}
	first3 := []pawl.Record{rec(1, 1, pawl.RunStarted), rec(2, 2, pawl.Note), rec(3, 3, pawl.Note)}
	if back = send(0, first3...); back.Code != "" || back.Cursor != 3 {
		t.Fatal(back)
	}
	for name, back := range map[string]wire.Back{"again": send(0, first3...), "from the future": send(9, rec(10, 4, pawl.RunDone)), "overlapping": send(2, rec(3, 3, pawl.Note), rec(4, 4, pawl.RunDone))} {
		if back.Code != wire.CodeCursor || back.Cursor != 3 {
			t.Errorf("%s: %+v", name, back)
		}
	}
	twisted := rec(5, 5, pawl.Note)
	twisted.At = time.Time{}
	for name, back := range map[string]wire.Back{"turned around": send(3, rec(5, 5, pawl.Note), rec(4, 4, pawl.Note)), "twice": send(3, rec(4, 4, pawl.Note), rec(4, 4, pawl.Note)), "without a time": send(3, twisted)} {
		if back.Code != wire.CodeForm {
			t.Errorf("%s: %+v", name, back)
		}
	}
	if b.s.a.DB.Int("SELECT COUNT(*) FROM marks") != 3 {
		t.Fatal("wrong records were stored")
	}
}

func first(code int, _ wire.Back) int { return code }

func TestRevokedKey(t *testing.T) {
	b := newBench(t)
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	l, stop := b.link(e, nil)
	runAll(b, e, w, 1, 2)
	b.same(j)
	b.s.a.DB.Run("UPDATE programs SET revoked_at=? WHERE id=?", platform.Now(), b.program)
	b.until("the link notices", func() bool { return strings.Contains(l.Status().Trouble, "taken back") })
	had := b.s.a.DB.Int("SELECT COUNT(*) FROM marks")
	runAll(b, e, w, 3, 4) // the program works on
	time.Sleep(300 * time.Millisecond)
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM marks"); n != had {
		t.Fatal("records arrived with a key that was taken back")
	}
	_ = stop()
	k := newKey()
	b.s.a.DB.Run("UPDATE programs SET key_id=?,secret=?,revoked_at=0 WHERE id=?", k.ID, b.s.a.Seal(k.Secret), b.program)
	b.key = k.String()
	b.link(e, nil)
	b.same(j) // nothing is missing and nothing is there twice
}

func TestPlanUsedUp(t *testing.T) {
	b := newBench(t)
	b.s.a.Meter(b.ws, "runs", 499) // of 500
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	l, _ := b.link(e, nil)
	runAll(b, e, w, 1)
	b.same(j)
	runAll(b, e, w, 1, 2)
	b.until("the deliveries stop", func() bool { return l.Status().Trouble != "" })
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns"); n != 1 || b.s.a.DB.Int("SELECT COUNT(*) FROM programs WHERE held<>''") != 1 {
		t.Fatal(n)
	}
	b.s.a.Meter(b.ws, "runs", -100) // a new month
	b.same(j)
	if b.s.a.DB.Int("SELECT COUNT(*) FROM programs WHERE held<>''") != 0 {
		t.Fatal("the program is still marked")
	}
}

func TestLargeAndSecretValues(t *testing.T) {
	type in struct {
		Name  string `json:"name"`
		Token string `json:"token" pawl:"secret"`
	}
	b := newBench(t)
	j := pawl.Memory()
	const token = "tok-9f8e7d6c5b"
	w := pawl.Define("large", 1, "", pawl.Step("make", func(c *pawl.Ctx, x in) (string, error) {
		c.Note("used %s", x.Token)
		return strings.Repeat("ü", 1_500_000), nil
	}).Then(pawl.Step("break", func(c *pawl.Ctx, _ string) (int, error) {
		x, _ := pawl.Input[in](c)
		return 0, pawl.Permanentf("no luck with %s", x.Token)
	})))
	e, _ := b.engine(j, w)
	b.link(e, nil)
	id := runAll(b, e, w, in{"a", token})[0]
	b.same(j)
	rs, _ := b.s.a.DB.All("SELECT body FROM marks UNION ALL SELECT body FROM found UNION ALL SELECT error FROM flowruns")
	if len(rs) < 8 {
		t.Fatal(len(rs))
	}
	for _, r := range rs {
		if strings.Contains(r.S("body"), token) {
			t.Fatalf("the secret has left the program: %.300s", r.S("body"))
		}
		if len(r.S("body")) > 2*wire.MaxData {
			t.Fatal("a value was not cut")
		}
	}
	run, _ := b.s.a.DB.One("SELECT * FROM flowruns WHERE run=?", id)
	recs, _ := b.s.recordsOf(run.I("id"))
	v := look(recs, nil, 0, true)
	if !strings.Contains(v.Steps[0].Out, "only the beginning") || !strings.Contains(v.Steps[1].Text, "no luck with "+pawl.Hidden) {
		t.Fatal(fmt.Sprintf("%.300s", v.Steps[0].Out), v.Steps[1].Text)
	}
}

type browser struct {
	t *testing.T
	b *bench
	c *http.Client
}

func (b *bench) sign(email string) *browser {
	jar, _ := cookiejar.New(nil)
	x := &browser{b.t, b, &http.Client{Jar: jar}}
	if code, _ := x.post("/login", url.Values{"email": {email}, "password": {"long-enough-pass"}}); code != 200 {
		b.t.Fatal("no sign-in", code)
	}
	return x
}

func (x *browser) do(q *http.Request) (int, string) {
	x.t.Helper()
	q.Header.Set("Origin", "http://"+x.b.addr)
	res, err := x.c.Do(q)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func (x *browser) get(path string) (int, string) {
	q, _ := http.NewRequest("GET", "http://"+x.b.addr+path, nil)
	return x.do(q)
}

func (x *browser) post(path string, f url.Values) (int, string) {
	q, _ := http.NewRequest("POST", "http://"+x.b.addr+path, strings.NewReader(f.Encode()))
	q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return x.do(q)
}

type reply struct {
	Yes  bool   `json:"yes"`
	Note string `json:"note,omitempty"`
}

func TestPeopleAnswer(t *testing.T) {
	b := newBench(t)
	var sent atomic.Int64
	w := pawl.Define("ask", 1, "", pawl.Ask[string, reply]("really", func(s string) pawl.Question { return pawl.Question{Title: "Send " + s + "?"} }).
		Then(pawl.Step("send", func(_ *pawl.Ctx, r reply) (string, error) {
			if sent.Add(1) == 1 {
				return "", errors.New("the line broke")
			}
			return "sent " + r.Note, nil
		}, pawl.Once())))
	j := pawl.Memory()
	e, _ := b.engine(j, w)
	var refuse atomic.Bool
	b.link(e, func(o *studio.Options) {
		o.Allow = func(_ context.Context, r studio.Request) error {
			if refuse.Load() || r.By != "Ann Archer" {
				return errors.New("not today")
			}
			return nil
		}
	})
	ann := b.sign("ann@example.com")
	id, _ := w.Start(t.Context(), e, "it")
	var ask int64
	open := func(kind string) func() bool {
		return func() bool {
			ask = b.s.a.DB.Int("SELECT COALESCE(MAX(id),0) FROM asks WHERE open=1 AND kind=?", kind)
			return ask > 0
		}
	}
	b.until("the question arrives", open("question"))
	path := func() string { return fmt.Sprintf("/app/waiting/%d", ask) }
	refuse.Store(true)
	ann.post(path(), url.Values{"in.yes": {"1"}, "in.note": {"<b>hé</b>"}})
	b.until("the program refuses", func() bool {
		return b.s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE status='refused' AND reply LIKE '%not today%' AND body=''") == 1
	})
	refuse.Store(false)
	// the answer of the studio to the reply gets lost, so that the request comes twice
	var lost atomic.Int64
	b.disturb(func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == wire.ReplyPath && lost.Add(1) == 1 {
			panic(http.ErrAbortHandler)
		}
		next.ServeHTTP(w, r)
	})
	ann.post(path(), url.Values{"in.yes": {"1"}, "in.note": {"<b>hé</b>"}})
	b.until("the reply gets lost", func() bool { return lost.Load() > 0 })
	b.s.a.DB.Run("UPDATE requests SET sent_at=1 WHERE status='sent'")
	b.until("the second reply says that it is done", func() bool { return b.s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE status='done'") == 1 })
	b.until("the step is unknown", open("unknown"))
	if _, page := ann.get("/app/waiting"); !strings.Contains(page, "Look at the other side first") {
		t.Fatal(page)
	}
	if _, page := ann.post(path(), url.Values{"do": {"use"}, "value": {"not json"}}); !strings.Contains(page, "Enter the result as JSON") {
		t.Fatal(page)
	}
	ann.post(path(), url.Values{"do": {"again"}})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	out, err := w.Wait(ctx, e, id)
	if err != nil || out != "sent <b>hé</b>" || sent.Load() != 2 {
		t.Fatal(out, err, sent.Load())
	}
	b.same(j)
	run := b.s.a.DB.Int("SELECT id FROM flowruns")
	_, page := ann.get(runHref(run))
	if strings.Contains(page, "<b>hé") || !strings.Contains(page, "Answer of Ann Archer<") || strings.Contains(page, "(studio ") {
		t.Fatal(page)
	}
	if _, page = ann.post(path(), url.Values{"do": {"again"}}); !strings.Contains(page, "already settled") {
		t.Fatal(page)
	}
}

func TestStartStopRepeat(t *testing.T) {
	b := newBench(t)
	var undone, tries atomic.Int64
	type in struct {
		City string    `json:"city" enum:"Oslo,Rome"`
		Days int       `json:"days" min:"1" max:"5"`
		When time.Time `json:"when,omitempty"`
		Tags []string  `json:"tags,omitempty"`
	}
	begin := pawl.Step("begin", func(_ *pawl.Ctx, x in) (string, error) {
		return x.City + fmt.Sprint(x.Days, len(x.Tags)), nil
	}, pawl.Undo(func(*pawl.Ctx, in, string) error { undone.Add(1); return nil }))
	w := pawl.Define("trip", 2, "", begin.Then(pawl.OnEvent[string, string]("sign", "sign", func(s string) string { return s })).Then(pawl.Step("end", func(_ *pawl.Ctx, s string) (string, error) {
		if tries.Add(1) == 1 {
			return "", pawl.Permanentf("bad luck")
		}
		return "ok " + s, nil
	})))
	j := pawl.Memory()
	e, _ := b.engine(j, w)
	l, _ := b.link(e, nil)
	b.until("connected", func() bool { return l.Status().Connected })
	ann := b.sign("ann@example.com")
	flow := b.s.a.DB.Int("SELECT id FROM flows")
	start := func(f url.Values) string {
		_, page := ann.post(fmt.Sprintf("/app/flows/%d/start", flow), f)
		return page
	}
	for want, f := range map[string]url.Values{
		"Fill in “days”":         {"in.city": {"Oslo"}},
		"has to be a number":     {"in.city": {"Oslo"}, "in.days": {"two"}},
		"The input does not fit": {"in.city": {"Paris"}, "in.days": {"2"}},
		"a date with a time":     {"in.city": {"Oslo"}, "in.days": {"2"}, "in.when": {"soon"}},
	} {
		if page := start(f); !strings.Contains(page, want) {
			t.Errorf("%q is missing", want)
		}
	}
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM requests"); n != 0 {
		t.Fatal(n)
	}
	good := url.Values{"in.city": {"Oslo"}, "in.days": {"2"}, "in.when": {"2027-01-05T10:00"}, "in.tags": {" a \n\nb"}}
	start(good)
	waits := func(n int64) func() bool {
		return func() bool {
			return b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE state='event'") == n
		}
	}
	b.until("the run waits", waits(1))
	run := b.s.a.DB.Int("SELECT id FROM flowruns")
	ann.post(runHref(run)+"/stop", url.Values{"undo": {"1"}, "why": {"no <i>need</i>"}})
	b.until("the run is stopped", func() bool { return b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE status='stopped'") == 1 })
	if undone.Load() != 1 {
		t.Fatal("it was not undone")
	}
	start(good)
	b.until("the second run waits", waits(1))
	if fresh, err := e.Send(t.Context(), "m1", "sign", "Oslo2 2", "go"); err != nil || !fresh {
		t.Fatal(err)
	}
	b.until("the run fails", func() bool { return b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE status='failed'") == 1 })
	failed, _ := b.s.a.DB.One("SELECT * FROM flowruns WHERE status='failed'")
	if failed.S("error_path") != "end" || failed.S("error") != "bad luck" {
		t.Fatal(failed)
	}
	if _, page := ann.post(runHref(failed.I("id"))+"/repeat", url.Values{"path": {"nowhere"}}); !strings.Contains(page, "never came to that step") {
		t.Fatal(page)
	}
	ann.post(runHref(failed.I("id"))+"/repeat", url.Values{"path": {"end"}})
	b.until("the repeated run ends", func() bool {
		return b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns WHERE status='done' AND from_run=?", failed.S("run")) == 1
	})
	again := b.s.a.DB.Int("SELECT id FROM flowruns WHERE status='done'")
	if _, page := ann.get(fmt.Sprintf("%s/compare?with=%d", runHref(failed.I("id")), again)); !strings.Contains(page, "first difference") || !strings.Contains(page, "ok go") {
		t.Fatal(page)
	}
	b.same(j)
	// what nobody fetches does not happen later
	b.s.a.DB.Run("UPDATE programs SET offers='answer' WHERE id=?", b.program)
	if page := start(good); !strings.Contains(page, "does not offer") {
		t.Fatal(page)
	}
}

func TestStartsExpire(t *testing.T) {
	b := newBench(t)
	w := count()
	j := pawl.Memory()
	e, _ := b.engine(j, w)
	l, stop := b.link(e, nil)
	b.until("connected", func() bool { return l.Status().Connected })
	_ = stop()
	ann := b.sign("ann@example.com")
	b.s.a.DB.Run("UPDATE flows SET graph=json_set(graph,'$.input',json('{\"type\":\"integer\"}'))")
	ann.post(fmt.Sprintf("/app/flows/%d/start", b.s.a.DB.Int("SELECT id FROM flows")), url.Values{"in": {"5"}})
	if b.s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE status='new'") != 1 {
		t.Fatal("there is no request")
	}
	b.s.a.DB.Run("UPDATE requests SET created_at=created_at-?", startsWithin+1)
	b.link(e, nil)
	time.Sleep(400 * time.Millisecond)
	if n := b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns"); n != 0 {
		t.Fatal("an old request has started a run")
	}
	b.s.tidy()
	if b.s.a.DB.Int("SELECT COUNT(*) FROM requests WHERE status='expired' AND body=''") != 1 {
		t.Fatal("the request has not expired")
	}
}

func TestHostileProgram(t *testing.T) {
	b := newBench(t)
	k, _ := wire.ParseKey(b.key)
	const evil = `"><img src=x onerror=alert(1)><script>alert(1)</script>'{{.}}` + "\u202e=1+1"
	graph := func(name string) pawl.Graph {
		return pawl.Graph{Name: name, Version: 1, About: evil, Parts: []pawl.Part{{Kind: "step", Name: "İ" + strings.ReplaceAll(evil, "/", "|"), About: evil},
			{Kind: "branch", Name: "b", Ways: []pawl.Way{{Label: evil}, {Label: "اليمين", Parts: []pawl.Part{{Kind: "ask", Name: "السؤال"}}}}}}}
	}
	name := strings.ReplaceAll(evil, "/", "|")
	if _, back := b.post(k, wire.HelloPath, wire.Hello{Protocol: 1, Journal: "j", Host: evil, Offers: []string{"start", "answer", "stop", "repeat", "resolve"}, Flows: []pawl.Graph{graph(name)}}, nil); back.Code != "" {
		t.Fatal(back)
	}
	deep := pawl.Part{Kind: "step", Name: "x"}
	for range 13 {
		deep = pawl.Part{Kind: "loop", Name: "x", Ways: []pawl.Way{{Parts: []pawl.Part{deep}}}}
	}
	many := pawl.Graph{Name: "m", Version: 1}
	for i := range 401 {
		many.Parts = append(many.Parts, pawl.Part{Kind: "step", Name: fmt.Sprint(i)})
	}
	for n, g := range map[string]pawl.Graph{"deep": {Name: "d", Version: 1, Parts: []pawl.Part{deep}}, "many": many, "kind": {Name: "k", Version: 1, Parts: []pawl.Part{{Kind: `x" onload="`, Name: "a"}}}, "slash": graph("a/b"), "no version": {Name: "a"}} {
		if _, back := b.post(k, wire.HelloPath, wire.Hello{Protocol: 1, Journal: "j", Flows: []pawl.Graph{g}}, nil); back.Code != wire.CodeForm {
			t.Errorf("%s was taken: %+v", n, back)
		}
	}
	data, _ := json.Marshal(map[string]any{evil: evil})
	question := &pawl.Waiting{For: "answer", Question: &pawl.Question{Title: evil, Text: evil, Form: json.RawMessage(`{"type":"object","properties":{"` + strings.ReplaceAll(strings.ReplaceAll(evil, `"`, `\"`), "\u202e", "") + `":{"type":"string","enum":["` + `</select><script>` + `"]}}}`)}}
	recs := []pawl.Record{rec(1, 1, pawl.RunStarted), rec(2, 2, pawl.StepStarted), rec(3, 3, pawl.StepFailed), rec(4, 4, pawl.Note), rec(5, 5, pawl.WaitStarted), rec(6, 6, "something new")}
	for i := range recs {
		recs[i].Run, recs[i].Workflow, recs[i].Data, recs[i].Text, recs[i].By, recs[i].Path, recs[i].Do = evil, name, data, evil, evil, evil+"[9]/#"+evil, evil
	}
	recs[4].Wait, recs[4].Path = question, "b/اليمين/السؤال"
	if _, back := b.post(k, wire.RecordsPath, wire.Batch{Journal: "j", Records: recs}, nil); back.Code != "" {
		t.Fatal(back)
	}
	ann := b.sign("ann@example.com")
	run, flow := b.s.a.DB.Int("SELECT id FROM flowruns"), b.s.a.DB.Int("SELECT id FROM flows")
	for _, p := range []string{"/app", "/app/history", "/app/history?q=%3Cscript", runHref(run), runHref(run) + "/compare?with=" + fmt.Sprint(run), "/app/flows", fmt.Sprintf("/app/flows/%d", flow), "/app/waiting", "/app/programs", "/app/alarms"} {
		code, page := ann.get(p)
		if code != 200 || strings.Contains(page, "<script>alert") || strings.Contains(page, "<img src=x") || strings.Contains(page, "</select><script>") {
			t.Errorf("%s: %d", p, code)
		}
	}
	if _, page := ann.get("/app/history?q=onerror"); !strings.Contains(page, runHref(run)) {
		t.Error("the search does not find it")
	}
	_, csv := ann.get("/app/history/export.csv")
	for _, line := range strings.Split(csv, "\n") {
		if strings.HasPrefix(line, "=") || strings.Contains(line, ",=") {
			t.Error(line)
		}
	}
	if code, x := ann.get(runHref(run) + "/run.json"); code != 200 || !json.Valid([]byte(x)) {
		t.Error("the export is not JSON")
	}
}

func TestSafe(t *testing.T) {
	for in, want := range map[string]string{"=1+1": "'=1+1", " +a": "' +a", "\t=x": "'\t=x", "＝a": "'＝a", "-5": "-5", "-x": "'-x", "ok": "ok", "": "", "@a": "'@a"} {
		if got := safe(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestDiffAndTime(t *testing.T) {
	l, r := diff("a\nb\nc", "a\nx\nc")
	if len(l) != 3 || !l[1].Own || l[0].Own || r[1].Text != "x" || !r[1].Own || r[2].Own {
		t.Fatal(l, r)
	}
	// three days of waiting do not press the work together
	base := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	at := func(kind pawl.Kind, path string, d time.Duration) pawl.Record {
		x := pawl.Record{Kind: kind, Path: path, At: base.Add(d), Try: 1}
		if kind == pawl.WaitStarted {
			x.Wait = &pawl.Waiting{For: "time"}
		}
		return x
	}
	day := 24 * time.Hour
	v := look([]pawl.Record{at(pawl.RunStarted, "", 0), at(pawl.StepStarted, "a", 0), at(pawl.StepDone, "a", time.Second), at(pawl.WaitStarted, "w", time.Second), at(pawl.WaitOver, "w", 3*day), at(pawl.StepStarted, "b", 3*day), at(pawl.StepDone, "b", 3*day+time.Second)}, nil, 0, true)
	if len(v.Gaps) != 1 || v.Gaps[0].Text != "2 d 23 h" || v.Steps[0].Spans[0].Wide < 35 || v.Steps[2].Spans[0].Wide < 35 || v.Steps[0].Busy != 1000 {
		t.Fatalf("%+v %+v", v.Gaps, v.Steps[0])
	}
	look([]pawl.Record{at(pawl.StepStarted, "a", 0)}, nil, base.UnixMilli(), false)
	look(nil, nil, 0, true)
}

func TestAlarms(t *testing.T) {
	b := newBench(t)
	add := func(kind string, amount int64) int64 {
		id, err := b.s.a.DB.Insert("alarm_rules", Row{"workspace_id": b.ws, "created_by": b.ann, "created_at": platform.Now(), "name": kind, "kind": kind, "amount": amount, "who": "viewer", "active": 1})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	b.s.a.DB.Run("DELETE FROM alarm_rules")
	rules := map[string]int64{"failed": add("failed", 0), "slow": add("slow", 5), "expensive": add("expensive", 2), "stuck": add("stuck", 10), "unanswered": add("unanswered", 10)}
	j, _ := b.s.a.DB.Insert("journals", Row{"workspace_id": b.ws, "program_id": b.program, "journal": "j"})
	now := platform.Now()
	make := func(r Row) int64 {
		for k, v := range (Row{"workspace_id": b.ws, "program_id": b.program, "journal_id": j, "run": platform.Token(5), "flow": "f", "version": 1, "started_ms": now * 1000, "moved_at": now, "created_at": now}) {
			if _, ok := r[k]; !ok {
				r[k] = v
			}
		}
		id, err := b.s.a.DB.Insert("flowruns", r)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	want := map[int64]string{
		make(Row{"status": "failed", "state": "failed"}):      "failed",
		make(Row{"busy_ms": 5001}):                            "slow",
		make(Row{"busy_ms": 4000}):                            "",
		make(Row{"micros": 20_001, "status": "done"}):         "expensive",
		make(Row{"state": "running", "moved_at": now - 700}):  "stuck",
		make(Row{"state": "event", "moved_at": now - 700}):    "",
		make(Row{"state": "question", "moved_at": now - 9e5}): "",
	}
	asked := make(Row{"state": "question", "moved_at": now - 700})
	want[asked] = "unanswered"
	// a step that is at work since 60 s counts from the moment on when the program came back
	atWork := func(up int64) int64 {
		p, _, _ := b.s.addProgram(b.ws, b.ann, "p")
		b.s.a.DB.Run("UPDATE programs SET seen_at=?,up_at=? WHERE id=?", now, up, p)
		id := make(Row{"program_id": p, "state": "running"})
		b.s.a.DB.Insert("steps", Row{"workspace_id": b.ws, "run_id": id, "path": "a", "place": "a", "status": "running", "begun_ms": (now - 60) * 1000})
		return id
	}
	want[atWork(now-900)], want[atWork(now)] = "slow", ""
	b.s.a.DB.Insert("asks", Row{"workspace_id": b.ws, "run_id": asked, "path": "p", "kind": "question", "title": "?", "created_at": now - 700})
	for range 2 { // a second look raises nothing again
		for id := range want {
			b.s.judge(id)
		}
		b.s.lookForTrouble()
	}
	for id, kind := range want {
		rs, _ := b.s.a.DB.All("SELECT * FROM alarms WHERE run_id=?", id)
		if kind == "" && len(rs) != 0 || kind != "" && (len(rs) != 1 || rs[0].I("rule_id") != rules[kind]) {
			t.Errorf("run %d should have %q and has %v", id, kind, rs)
		}
	}
}

func TestRetention(t *testing.T) {
	b := newBench(t)
	j := pawl.Memory()
	w := count()
	e, _ := b.engine(j, w)
	b.link(e, nil)
	runAll(b, e, w, 1, 2)
	b.same(j)
	old := b.s.a.DB.Int("SELECT MIN(id) FROM flowruns")
	b.s.a.DB.Run("UPDATE flowruns SET ended_ms=ended_ms-15*86400000 WHERE id=?", old)
	b.s.tidy()
	for _, table := range []string{"flowruns WHERE id=?", "marks WHERE run_id=?", "steps WHERE run_id=?", "found WHERE run_id=?"} {
		if n := b.s.a.DB.Int("SELECT COUNT(*) FROM "+table, old); n != 0 {
			t.Errorf("%s: %d are left", table, n)
		}
	}
	if b.s.a.DB.Int("SELECT COUNT(*) FROM flowruns") != 1 || b.s.a.DB.Int("SELECT COUNT(*) FROM found") == 0 {
		t.Fatal("too much was removed")
	}
}
