package studio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/wire"
	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

const key = "pawl_0123456789abcdef_00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// fake answers like a studio whose clock is wrong by skew.
func fake(t *testing.T, skew time.Duration, forge bool, got *atomic.Int64) *httptest.Server {
	k, _ := wire.ParseKey(key)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		at, nonce := r.Header.Get(wire.HeadTime), r.Header.Get(wire.HeadNonce)
		if !wire.Same(r.Header.Get(wire.HeadSign), wire.SignRequest(k.Secret, r.URL.Path, at, nonce, body)) {
			t.Error("the signature does not fit")
		}
		if strings.Contains(string(body)+r.Header.Get(wire.HeadKey), k.Secret) {
			t.Error("the secret was sent")
		}
		back, now := wire.Back{}, time.Now().Add(skew)
		back.Now = now
		ms, _ := strconv.ParseInt(at, 10, 64)
		if d := now.Sub(time.UnixMilli(ms)); d.Abs() > wire.Skew {
			back.Code = wire.CodeClock
		} else if r.URL.Path == wire.RecordsPath {
			var b wire.Batch
			_ = json.Unmarshal(body, &b)
			back.Cursor = b.After + int64(len(b.Records))
			got.Store(back.Cursor)
		} else if r.URL.Path == wire.WaitPath {
			select {
			case <-time.After(20 * time.Millisecond):
			case <-r.Context().Done():
			}
		}
		b, _ := json.Marshal(back)
		sign := wire.SignBack(k.Secret, nonce, 200, b)
		if forge {
			sign = wire.SignBack(k.Secret, "another request", 200, b)
		}
		w.Header().Set(wire.HeadSign, sign)
		_, _ = w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func run(t *testing.T, url string) *Link {
	t.Helper()
	e := pawl.New(pawl.Memory(), pawl.Options{Poll: 5 * time.Millisecond})
	w := pawl.Define("w", 1, "", pawl.Step("a", func(_ *pawl.Ctx, n int) (int, error) { return n, nil }))
	if err := e.Add(w); err != nil {
		t.Fatal(err)
	}
	l, err := Connect(e, Options{URL: url, Key: key, Retry: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 2)
	go func() { _ = l.Run(ctx); done <- true }()
	go func() { _ = e.Work(ctx); done <- true }()
	t.Cleanup(func() { cancel(); <-done; <-done })
	if _, err := w.Start(ctx, e, 1); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestWrongClocks(t *testing.T) {
	for _, skew := range []time.Duration{0, 9 * time.Hour, -400 * 24 * time.Hour} {
		var got atomic.Int64
		l := run(t, fake(t, skew, false, &got).URL)
		for end := time.Now().Add(10 * time.Second); got.Load() < 4; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%v: %+v", skew, l.Status())
			}
		}
	}
}

func TestForgedStudio(t *testing.T) {
	var got atomic.Int64
	l := run(t, fake(t, 0, true, &got).URL)
	for end := time.Now().Add(10 * time.Second); !strings.Contains(l.Status().Trouble, "not signed"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(l.Status())
		}
	}
	if got.Load() != 0 {
		t.Fatal("records went to somebody who is not the studio")
	}
}

func TestConnect(t *testing.T) {
	e := pawl.New(pawl.Memory(), pawl.Options{})
	for name, o := range map[string]Options{
		"no key":         {URL: "https://example.com"},
		"short key":      {URL: "https://example.com", Key: "pawl_a_b"},
		"no address":     {Key: key},
		"another scheme": {URL: "ftp://example.com", Key: key},
		"plain":          {URL: "http://example.com", Key: key},
		"plain look":     {URL: "http://127.0.0.1.example.com", Key: key},
		"unknown offer":  {URL: "https://example.com", Key: key, Offer: []string{"shell"}},
	} {
		if _, err := Connect(e, o); err == nil {
			t.Error(name)
		} else if o.Key != "" && strings.Contains(err.Error(), "00112233") {
			t.Error("the key is in the error")
		}
	}
	for _, u := range []string{"https://example.com/", "http://localhost:80", "http://127.0.0.1:1", "http://[::1]:1"} {
		if _, err := Connect(e, Options{URL: u, Key: key}); err != nil {
			t.Error(u, err)
		}
	}
}
