// Package model talks to language models. Client works with every service that
// has an OpenAI-compatible address, also a local one, and Script plays written
// answers for tests and for trying things out without a model.
package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

// Message is one part of a conversation.
type Message struct {
	Role  string `json:"role"` // system, user, assistant or tool
	Text  string `json:"text,omitempty"`
	Calls []Call `json:"calls,omitempty"` // what the assistant wants to use
	For   string `json:"for,omitempty"`   // with the role tool: the ID of the call
}

// Call is a wish of the model to use a tool.
type Call struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	Args string `json:"args"` // JSON, as the model wrote it
}

// Tool describes a tool to the model.
type Tool struct {
	Name  string
	About string
	Args  *schema.Schema
}

// Request is what a model gets.
type Request struct {
	Messages []Message
	Tools    []Tool
	MaxOut   int // limit for the tokens of the answer, 0 leaves it to the service
	// Emit gets the text while it is written, if it is set.
	Emit func(string)
}

// Answer is what comes back.
type Answer struct {
	Message Message    `json:"message"`
	Used    pawl.Usage `json:"used"`
}

// Model gives an answer to a conversation. Errors are marked with pawl.NotDone
// when nothing was paid for, with pawl.Permanent when a repetition cannot help,
// and not at all when nobody knows.
type Model interface {
	Ask(ctx context.Context, r Request) (Answer, error)
}

// Client is a Model behind an OpenAI-compatible address.
type Client struct {
	Base string // such as http://localhost:11434/v1
	Key  string
	Name string
	// Price of a million tokens in millionths of a dollar, for the costs: 150_000 is 15 cents.
	PriceIn, PriceOut int64
	// HTTP is used for the requests, default is a client that follows no redirects.
	HTTP *http.Client
}

var plainHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

const maxAnswer = 8 << 20

type wireCall struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name string `json:"name,omitempty"`
		Args string `json:"arguments"`
	} `json:"function"`
}

type wireMessage struct {
	Role    string     `json:"role,omitempty"`
	Content *string    `json:"content"`
	Calls   []wireCall `json:"tool_calls,omitempty"`
	For     string     `json:"tool_call_id,omitempty"`
}

type wireAnswer struct {
	Model   string `json:"model"`
	Choices []struct {
		Message wireMessage `json:"message"`
		Delta   wireMessage `json:"delta"`
		Finish  string      `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		In  int64 `json:"prompt_tokens"`
		Out int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// Ask sends one request. It never repeats a request by itself.
func (m *Client) Ask(ctx context.Context, r Request) (Answer, error) {
	var none Answer
	body := map[string]any{"model": m.Name}
	ms := []wireMessage{}
	for _, x := range r.Messages {
		w := wireMessage{Role: x.Role, Content: &x.Text, For: x.For}
		for _, c := range x.Calls {
			k := wireCall{ID: c.ID, Type: "function"}
			k.Function.Name, k.Function.Args = c.Tool, c.Args
			w.Calls = append(w.Calls, k)
		}
		if len(w.Calls) > 0 && x.Text == "" {
			w.Content = nil
		}
		ms = append(ms, w)
	}
	body["messages"] = ms
	if len(r.Tools) > 0 {
		ts := []any{}
		for _, t := range r.Tools {
			ts = append(ts, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.About, "parameters": t.Args}})
		}
		body["tools"] = ts
	}
	if r.MaxOut > 0 {
		body["max_tokens"] = r.MaxOut
	}
	if r.Emit != nil {
		body["stream"], body["stream_options"] = true, map[string]any{"include_usage": true}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return none, pawl.Permanent(err)
	}
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.Base, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return none, pawl.Permanentf("the address of the model is not valid")
	}
	q.Header.Set("Content-Type", "application/json")
	if m.Key != "" {
		q.Header.Set("Authorization", "Bearer "+m.Key)
	}
	h := m.HTTP
	if h == nil {
		h = plainHTTP
	}
	res, err := h.Do(q)
	if err != nil {
		return none, notSent(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, res.Body, 1<<16)
		return none, refused(res)
	}
	var a Answer
	if r.Emit != nil && strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		a, err = readStream(res.Body, r.Emit)
	} else {
		a, err = readWhole(res.Body)
		if err == nil && r.Emit != nil && a.Message.Text != "" {
			r.Emit(a.Message.Text)
		}
	}
	if err != nil {
		return none, err
	}
	if a.Used.Model == "" {
		a.Used.Model = m.Name
	}
	a.Used.Requests = 1
	a.Used.Micros = (a.Used.In*m.PriceIn + a.Used.Out*m.PriceOut + 999_999) / 1_000_000
	return a, nil
}

// notSent decides whether a request can have reached the model.
func notSent(err error) error {
	var dns *net.DNSError
	var op *net.OpError
	text := errors.New("the model cannot be reached")
	if errors.As(err, &dns) || errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &op) && op.Op == "dial" {
		return pawl.NotDone(text)
	}
	if u, ok := errors.AsType[*url.Error](err); ok && u.Timeout() {
		return errors.New("the model did not answer in time, the request may have been carried out")
	}
	return errors.New("the connection to the model broke off, the request may have been carried out")
}

func refused(res *http.Response) error {
	text := fmt.Errorf("the model service answered with status %d", res.StatusCode)
	switch c := res.StatusCode; {
	case c == http.StatusTooManyRequests, c == http.StatusServiceUnavailable:
		if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 {
			return pawl.RetryAfter(text, min(time.Duration(s)*time.Second, time.Hour))
		}
		return pawl.NotDone(text)
	case c >= 500:
		return text // a gateway may have lost an answer that was paid for
	}
	return pawl.Permanent(text)
}

var errForm = errors.New("the answer of the model cannot be read")

func readWhole(r io.Reader) (Answer, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxAnswer+1))
	if err != nil {
		return Answer{}, errors.New("the answer of the model broke off")
	}
	var w wireAnswer
	if len(b) > maxAnswer || json.Unmarshal(b, &w) != nil || len(w.Choices) == 0 {
		return Answer{}, errForm
	}
	m := w.Choices[0].Message
	a := Answer{Message: Message{Role: "assistant"}}
	if m.Content != nil {
		a.Message.Text = *m.Content
	}
	for _, c := range m.Calls {
		a.Message.Calls = append(a.Message.Calls, Call{c.ID, c.Function.Name, c.Function.Args})
	}
	count(&a, w)
	return a, nil
}

func count(a *Answer, w wireAnswer) {
	if w.Model != "" {
		a.Used.Model = w.Model
	}
	if w.Usage != nil {
		a.Used.In, a.Used.Out = max(0, w.Usage.In), max(0, w.Usage.Out)
	}
}

func readStream(r io.Reader, emit func(string)) (Answer, error) {
	a := Answer{Message: Message{Role: "assistant"}}
	var text strings.Builder
	calls, whole := map[int]*Call{}, false
	s := bufio.NewScanner(io.LimitReader(r, maxAnswer))
	s.Buffer(nil, maxAnswer)
	for s.Scan() {
		line, ok := strings.CutPrefix(s.Text(), "data:")
		if !ok {
			continue
		}
		if line = strings.TrimSpace(line); line == "[DONE]" {
			whole = true
			break
		}
		var w wireAnswer
		if json.Unmarshal([]byte(line), &w) != nil {
			return a, errForm
		}
		count(&a, w)
		if len(w.Choices) == 0 {
			continue
		}
		whole = whole || w.Choices[0].Finish != ""
		d := w.Choices[0].Delta
		if d.Content != nil && *d.Content != "" {
			text.WriteString(*d.Content)
			emit(*d.Content)
		}
		for _, c := range d.Calls {
			if c.Index < 0 || c.Index > 100 {
				return a, errForm
			}
			k := calls[c.Index]
			if k == nil {
				k = &Call{}
				calls[c.Index] = k
			}
			if c.ID != "" {
				k.ID = c.ID
			}
			k.Tool += c.Function.Name
			k.Args += c.Function.Args
		}
	}
	if s.Err() != nil || !whole {
		return a, errors.New("the answer of the model broke off")
	}
	a.Message.Text = text.String()
	for i := range 101 {
		if k := calls[i]; k != nil {
			a.Message.Calls = append(a.Message.Calls, *k)
		}
	}
	return a, nil
}

// Script is a Model that gives written answers, one after the other. It counts
// words in place of tokens. When it has no answers left, it returns an error.
type Script struct {
	mu      sync.Mutex
	answers []func(Request) (Answer, error)
	asked   []Request
}

// NewScript makes a Script. Each entry is a string for a text, a Call or a
// []Call for tools, an error, or a func(Request) (Answer, error).
func NewScript(entries ...any) *Script {
	s := &Script{}
	for i, x := range entries {
		var a Answer
		a.Message.Role = "assistant"
		switch v := x.(type) {
		case string:
			a.Message.Text = v
		case Call:
			a.Message.Calls = []Call{v}
		case []Call:
			a.Message.Calls = v
		case error:
			s.answers = append(s.answers, func(Request) (Answer, error) { return Answer{}, v })
			continue
		case func(Request) (Answer, error):
			s.answers = append(s.answers, v)
			continue
		default:
			panic(fmt.Sprintf("model: entry %d of the script is a %T", i, x))
		}
		for n := range a.Message.Calls {
			if a.Message.Calls[n].ID == "" {
				a.Message.Calls[n].ID = fmt.Sprintf("call-%d-%d", i+1, n+1)
			}
		}
		s.answers = append(s.answers, func(Request) (Answer, error) { return a, nil })
	}
	return s
}

// Ask gives the next answer.
func (s *Script) Ask(ctx context.Context, r Request) (Answer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return Answer{}, pawl.NotDone(ctx.Err())
	}
	if len(s.asked) >= len(s.answers) {
		return Answer{}, pawl.Permanentf("the script has only %d answers", len(s.answers))
	}
	f := s.answers[len(s.asked)]
	s.asked = append(s.asked, r)
	a, err := f(r)
	if err != nil {
		return a, err
	}
	if a.Used == (pawl.Usage{}) {
		for _, m := range r.Messages {
			a.Used.In += int64(len(strings.Fields(m.Text)))
		}
		a.Used.Out, a.Used.Requests, a.Used.Model = int64(len(strings.Fields(a.Message.Text))), 1, "script"
	}
	if r.Emit != nil {
		for w := range strings.SplitAfterSeq(a.Message.Text, " ") {
			r.Emit(w)
		}
	}
	return a, nil
}

// Asked returns the requests so far.
func (s *Script) Asked() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.asked...)
}
