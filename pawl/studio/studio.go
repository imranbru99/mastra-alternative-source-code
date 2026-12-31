// Package studio connects an engine with the studio, the web application of
// this module, where people see the runs of all their programs, start new ones
// and answer questions.
//
// The program calls the studio, never the other way round, so no port has to be
// opened. The studio cannot run code: it can only ask for what the engine
// offers, and Options.Allow can refuse. When the studio is away, the program
// works on, and what has happened is delivered later, in order and once.
package studio

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// Request is a wish of a person in the studio.
type Request struct {
	Kind     string // start, answer, resolve, stop or repeat
	Workflow string
	Run      string // empty with start
	Path     string // the step, with answer, resolve and repeat
	Data     json.RawMessage
	By       string // the name of the person, as the studio knows it
}

// Options of a Link.
type Options struct {
	URL string // the address of the studio, such as https://studio.example.com
	Key string // from the page Programs in the studio
	// Plain allows http to an address that is not on this machine. The deliveries are signed even so, but everybody on the way can read them.
	Plain bool
	// Offer limits what the studio may ask for: start, answer, resolve, stop and repeat. Default is all of it. An empty list that is not nil offers nothing.
	Offer []string
	// Allow is asked before a request is carried out. An error refuses it, and its text is shown to the person.
	Allow func(ctx context.Context, r Request) error
	// Retry is the longest pause after the studio could not be reached, default 30 s.
	Retry time.Duration
	Host  string // the name of this machine as the studio shows it, default is the one of the system
	Log   *slog.Logger
	HTTP  *http.Client
}

// Status of a Link.
type Status struct {
	Connected bool
	Delivered int64  // the number of the last record that the studio has
	Trouble   string // why it is not connected
}

// Link is the connection of one engine with one studio.
type Link struct {
	e      *pawl.Engine
	opt    Options
	key    wire.Key
	reader string
	send   *http.Client

	mu     sync.Mutex
	status Status
	offset time.Duration
}

var kinds = []string{wire.Start, wire.Answer, wire.Resolve, wire.Stop, wire.Repeat}

// Connect checks the options and makes a Link. Call Run to use it.
func Connect(e *pawl.Engine, o Options) (*Link, error) {
	k, err := wire.ParseKey(o.Key)
	if err != nil {
		return nil, fmt.Errorf("studio: %w", err)
	}
	u, err := url.Parse(strings.TrimRight(o.URL, "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("studio: the address has to begin with https:// or http://")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && !o.Plain && u.Hostname() != "localhost" && !(ip != nil && ip.IsLoopback()) {
		return nil, errors.New("studio: use https, or set Plain if the way to the studio is safe")
	}
	o.URL = u.String()
	if o.Offer == nil {
		o.Offer = kinds
	}
	for _, x := range o.Offer {
		if !slices.Contains(kinds, x) {
			return nil, fmt.Errorf("studio: %q cannot be offered, only %s", x, strings.Join(kinds, ", "))
		}
	}
	if o.Retry <= 0 {
		o.Retry = 30 * time.Second
	}
	if o.Host == "" {
		o.Host, _ = os.Hostname()
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	l := &Link{e: e, opt: o, key: k, reader: "studio " + o.URL, send: o.HTTP}
	if l.send == nil {
		l.send = &http.Client{Timeout: 70 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return l, nil
}

// Status tells how the connection is.
func (l *Link) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

type refusal struct{ wire.Back }

func (r *refusal) Error() string { return "the studio says: " + r.Text }

// ErrOldJournal says that the studio knows records that are no longer in the
// journal, for example because an old copy of it was restored. New records would
// get numbers that are taken, so nothing is delivered.
var ErrOldJournal = errors.New("studio: the journal is older than what the studio has received from it")

func (l *Link) call(ctx context.Context, path string, in any) (wire.Back, error) {
	var back wire.Back
	body, err := json.Marshal(in)
	if err != nil {
		return back, err
	}
	for range 2 {
		l.mu.Lock()
		at := strconv.FormatInt(time.Now().Add(l.offset).UnixMilli(), 10)
		l.mu.Unlock()
		nonce := rand.Text()
		q, err := http.NewRequestWithContext(ctx, http.MethodPost, l.opt.URL+path, bytes.NewReader(body))
		if err != nil {
			return back, err
		}
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set(wire.HeadKey, l.key.ID)
		q.Header.Set(wire.HeadTime, at)
		q.Header.Set(wire.HeadNonce, nonce)
		q.Header.Set(wire.HeadSign, wire.SignRequest(l.key.Secret, path, at, nonce, body))
		res, err := l.send.Do(q)
		if err != nil {
			return back, errors.New("the studio cannot be reached")
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxBody+1))
		_ = res.Body.Close()
		if err != nil {
			return back, errors.New("the connection to the studio broke off")
		}
		if !wire.Same(res.Header.Get(wire.HeadSign), wire.SignBack(l.key.Secret, nonce, res.StatusCode, b)) {
			return back, fmt.Errorf("the answer (status %d) is not signed by the studio: check the address and the key", res.StatusCode)
		}
		back = wire.Back{}
		if err := json.Unmarshal(b, &back); err != nil {
			return back, errors.New("the answer of the studio cannot be read")
		}
		if back.Code == wire.CodeClock {
			l.mu.Lock()
			l.offset = time.Until(back.Now)
			l.mu.Unlock()
			continue
		}
		if back.Code != "" {
			return back, &refusal{back}
		}
		return back, nil
	}
	return back, errors.New("the clock of this program and the clock of the studio do not agree")
}

// Run keeps the connection until ctx ends. It returns early only with
// ErrOldJournal. Trouble with the network or with the key is written to the log
// and shown by Status, and Run keeps trying.
func (l *Link) Run(ctx context.Context) error {
	pause := time.Second / 4
	for ctx.Err() == nil {
		began := time.Now()
		err := l.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, ErrOldJournal) {
			l.trouble(err)
			return err
		}
		l.trouble(err)
		if time.Since(began) > time.Minute {
			pause = time.Second / 4
		}
		if r, ok := errors.AsType[*refusal](err); ok && (r.Code == wire.CodeRevoked || r.Code == wire.CodeQuota) {
			pause = l.opt.Retry
		}
		sleep(ctx, pause)
		pause = min(pause*2, l.opt.Retry)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (l *Link) trouble(err error) {
	if err == nil {
		return
	}
	l.mu.Lock()
	news := l.status.Trouble != err.Error()
	l.status.Connected, l.status.Trouble = false, err.Error()
	l.mu.Unlock()
	if news {
		l.opt.Log.Warn("pawl: not connected with the studio, the program works on", "why", err)
	}
}

// session says hello, then delivers and listens until something goes wrong.
func (l *Link) session(ctx context.Context) error {
	back, err := l.call(ctx, wire.HelloPath, wire.Hello{Protocol: wire.Version, Journal: l.e.Journal().ID(), Program: l.e.Name(), Host: l.opt.Host, Offers: l.opt.Offer, Flows: l.e.Graphs()})
	if err != nil {
		return err
	}
	if err := l.sameJournal(ctx, back.Cursor); err != nil {
		return err
	}
	l.mu.Lock()
	l.status = Status{Connected: true, Delivered: back.Cursor}
	l.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	wg.Go(func() { cancel(l.deliver(ctx, back.Cursor)) })
	if len(l.opt.Offer) > 0 {
		wg.Go(func() { cancel(l.listen(ctx)) })
	}
	wg.Wait()
	return context.Cause(ctx)
}

func (l *Link) sameJournal(ctx context.Context, cursor int64) error {
	j := l.e.Journal()
	mark, err := j.Marked(ctx, l.reader)
	if err != nil || cursor <= mark {
		return err
	}
	// the studio has more than we remember: that is what was sent just before a crash, and it must be here
	recs, err := j.Since(ctx, cursor-1, 1)
	if err == nil && (len(recs) == 0 || recs[0].Seq != cursor) {
		return ErrOldJournal
	}
	return err
}

func (l *Link) deliver(ctx context.Context, cursor int64) error {
	j := l.e.Journal()
	for idle := 0; ; {
		recs, err := j.Since(ctx, cursor, 200)
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			idle++
			sleep(ctx, time.Duration(min(idle*50, 500))*time.Millisecond)
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			continue
		}
		idle = 0
		b, size := wire.Batch{Journal: j.ID(), After: cursor}, 0
		for _, r := range recs {
			r = wire.Trim(r)
			x, _ := json.Marshal(r)
			if size += len(x); size > wire.MaxBatch && len(b.Records) > 0 {
				break
			}
			b.Records = append(b.Records, r)
		}
		back, err := l.call(ctx, wire.RecordsPath, b)
		if err != nil {
			r, ok := errors.AsType[*refusal](err)
			if !ok || r.Code != wire.CodeCursor {
				return err
			}
			// another process with the same journal was faster, or an answer got lost
			if err := l.sameJournal(ctx, back.Cursor); err != nil {
				return err
			}
			if back.Cursor == cursor {
				return err
			}
		}
		cursor = back.Cursor
		if err := j.Mark(ctx, l.reader, cursor); err != nil {
			return err
		}
		l.mu.Lock()
		l.status.Delivered = cursor
		l.mu.Unlock()
	}
}

func (l *Link) listen(ctx context.Context) error {
	for {
		back, err := l.call(ctx, wire.WaitPath, wire.Wait{Journal: l.e.Journal().ID(), Seconds: 25})
		if err != nil {
			return err
		}
		for _, r := range back.Requests {
			run, err := l.carry(ctx, r)
			rep := wire.Reply{Journal: l.e.Journal().ID(), ID: r.ID, OK: err == nil, Run: run}
			if err != nil {
				if ctx.Err() != nil {
					return context.Cause(ctx) // it comes again
				}
				rep.Text = strings.TrimPrefix(err.Error(), "pawl: ")
			}
			if _, err := l.call(ctx, wire.ReplyPath, rep); err != nil {
				return err
			}
		}
	}
}

// carry does what a person has asked for. Everything in it can happen twice without harm.
func (l *Link) carry(ctx context.Context, r wire.Request) (string, error) {
	if !slices.Contains(l.opt.Offer, r.Kind) {
		return "", errors.New("this program does not offer that")
	}
	if l.opt.Allow != nil {
		if err := l.opt.Allow(ctx, Request{Kind: r.Kind, Workflow: r.Workflow, Run: r.Run, Path: r.Path, Data: r.Data, By: r.By}); err != nil {
			return "", fmt.Errorf("the program refuses: %w", err)
		}
	}
	id := pawl.ID("studio-" + r.ID)
	switch r.Kind {
	case wire.Start:
		return l.e.StartJSON(ctx, r.Workflow, r.Data, id, pawl.By(r.By))
	case wire.Repeat:
		return l.e.Repeat(ctx, r.Run, r.Path, id, pawl.By(r.By))
	case wire.Answer:
		return r.Run, l.mine(ctx, r, l.e.Answer(ctx, r.Run, r.Path, r.Data, tag(r)))
	case wire.Stop:
		return r.Run, l.mine(ctx, r, l.e.Stop(ctx, r.Run, r.Text, r.Undo, tag(r)))
	case wire.Resolve:
		d := pawl.Again()
		switch r.Do {
		case "again":
		case "use":
			d = pawl.Use(r.Data)
		case "fail":
			d = pawl.GiveUp(r.Text)
		default:
			return "", errors.New("this is not a decision")
		}
		return r.Run, l.mine(ctx, r, l.e.Resolve(ctx, r.Run, r.Path, d, tag(r)))
	}
	return "", errors.New("this program does not know what that is")
}

// tag is the name of the person with the number of the request, which tells a repeated request from a second person.
func tag(r wire.Request) string { return r.By + " (studio " + r.ID + ")" }

// mine turns the refusal of a request that comes for the second time into success.
func (l *Link) mine(ctx context.Context, r wire.Request, err error) error {
	if !errors.Is(err, pawl.ErrTaken) && !errors.Is(err, pawl.ErrEnded) && !errors.Is(err, pawl.ErrNotWaiting) {
		return err
	}
	recs, e := l.e.Records(ctx, r.Run)
	if e == nil && slices.ContainsFunc(recs, func(x pawl.Record) bool { return x.By == tag(r) }) {
		return nil
	}
	return err
}
