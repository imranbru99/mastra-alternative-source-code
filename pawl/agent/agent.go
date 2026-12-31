// Package agent lets a language model work with tools inside of a pawl step.
// Every request to the model and every use of a tool is a call of its own in the
// journal, so a restart goes on in the middle of the conversation. A request
// whose outcome is unknown is not sent again without asking a person, because it
// may have been paid for.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/schema"
)

// Tool is something that the model may use.
type Tool struct {
	name, about string
	args        *schema.Schema
	run         func(c *pawl.Ctx, args []byte) (string, error)
	once        bool
	err         error
}

var toolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,50}$`)

// NewTool makes a tool out of a function. What the model has to fill in is made
// from the struct A and its tags, see the package schema. What the model writes
// is checked against it before the function is called.
//
// An error of the function is told to the model, which can then do something
// else. An error marked with pawl.Permanent ends the step.
func NewTool[A, O any](name, about string, f func(c *pawl.Ctx, args A) (O, error)) Tool {
	t := Tool{name: name, about: about}
	if t.args, t.err = schema.Of[A](); t.err == nil && (reflect.TypeFor[A]().Kind() != reflect.Struct || t.args.Type != "object") {
		t.err = fmt.Errorf("agent: the arguments of %q are not a struct", name)
	}
	if !toolName.MatchString(name) {
		t.err = fmt.Errorf("agent: the tool name %q may only have letters without accents, digits, _ and -", name)
	}
	t.run = func(c *pawl.Ctx, args []byte) (string, error) {
		var a A
		if err := json.Unmarshal(args, &a); err != nil {
			return "", errors.New("the arguments cannot be read")
		}
		o, err := f(c, a)
		if err != nil {
			return "", err
		}
		if s, ok := any(o).(string); ok {
			return s, nil
		}
		b, err := json.Marshal(o)
		return string(b), err
	}
	return t
}

// Once marks a tool whose effect must not happen twice, see pawl.Once.
func (t Tool) Once() Tool { t.once = true; return t }

// Agent is a model with a task, tools and limits.
type Agent struct {
	Model  model.Model
	Task   string // what it is for, sent as the system message
	Tools  []Tool
	Rounds int // requests to the model, default 8
	MaxOut int // tokens of each answer, 0 leaves it to the service
	// MaxMicros ends the work when the requests so far have cost this many millionths of a dollar. 0 is no limit.
	MaxMicros int64
	// Memory keeps the last messages of earlier conversations. Without it each step begins anew.
	Memory Memory
	// Keep is the number of earlier messages that are sent along, default 20.
	Keep int
	// Longest is the number of bytes of a tool's result that the model gets to see, default 20,000.
	Longest int
	// Emit gets the text while the model writes it, for a page or a terminal. It is not called again for a request that is already in the journal.
	Emit func(run, text string)
}

// Memory keeps conversations. The key is chosen by the caller of Run.
type Memory interface {
	Load(c *pawl.Ctx, key string, last int) ([]model.Message, error)
	// Save adds messages. id is the same when the same messages are saved again after a crash, and they must then not be added twice.
	Save(c *pawl.Ctx, key, id string, ms []model.Message) error
}

// Result is what an agent has reached.
type Result struct {
	Text   string     `json:"text"`
	Rounds int        `json:"rounds"`
	Used   pawl.Usage `json:"used"`
}

// ErrLimit is the cause when an agent reaches its limit of rounds or money.
var ErrLimit = errors.New("agent: a limit is reached")

// Run lets the agent answer a message. Call it in a step, once for each step or
// with different names. With a Memory, key names the conversation.
func (a Agent) Run(c *pawl.Ctx, name, key, message string) (Result, error) {
	var res Result
	if a.Model == nil {
		return res, pawl.Permanentf("agent: there is no model")
	}
	rounds, keep, longest := or(a.Rounds, 8), or(a.Keep, 20), or(a.Longest, 20_000)
	tools, infos := map[string]Tool{}, []model.Tool{}
	for _, t := range a.Tools {
		if t.err != nil {
			return res, pawl.Permanent(t.err)
		}
		if _, twice := tools[t.name]; twice {
			return res, pawl.Permanentf("agent: the tool %q is there twice", t.name)
		}
		tools[t.name] = t
		infos = append(infos, model.Tool{Name: t.name, About: t.about, Args: t.args})
	}
	ms := []model.Message{}
	if a.Task != "" {
		ms = append(ms, model.Message{Role: "system", Text: a.Task})
	}
	if a.Memory != nil {
		// the same memory for every try, also when another conversation has gone on in the meantime
		old, err := pawl.Do(c, name+" memory", func(k *pawl.Ctx) ([]model.Message, error) { return a.Memory.Load(k, key, keep) })
		if err != nil {
			return res, err
		}
		ms = append(ms, clean(old)...)
	}
	begin := len(ms)
	ms = append(ms, model.Message{Role: "user", Text: message})
	for i := 1; i <= rounds; i++ {
		ans, err := pawl.Do(c, fmt.Sprintf("%s model %d", name, i), func(k *pawl.Ctx) (model.Answer, error) {
			r := model.Request{Messages: ms, MaxOut: a.MaxOut, Tools: infos}
			if a.Emit != nil {
				r.Emit = func(t string) { a.Emit(c.Run(), t) }
			}
			ans, err := a.Model.Ask(k, r)
			if err == nil {
				k.Spend(ans.Used)
			}
			return ans, err
		}, pawl.Once())
		if err != nil {
			return res, err
		}
		res.Rounds, res.Used.In, res.Used.Out = i, res.Used.In+ans.Used.In, res.Used.Out+ans.Used.Out
		res.Used.Micros, res.Used.Requests, res.Used.Model = res.Used.Micros+ans.Used.Micros, res.Used.Requests+ans.Used.Requests, ans.Used.Model
		ans.Message.Role = "assistant"
		ms = append(ms, ans.Message)
		if len(ans.Message.Calls) == 0 {
			res.Text = ans.Message.Text
			if a.Memory != nil {
				_, err = pawl.Do(c, name+" remember", func(k *pawl.Ctx) (bool, error) { return true, a.Memory.Save(k, key, k.Key(), ms[begin:]) })
			}
			return res, err
		}
		if a.MaxMicros > 0 && res.Used.Micros >= a.MaxMicros {
			return res, pawl.Permanent(fmt.Errorf("%w: the requests have cost %d millionths of a dollar", ErrLimit, res.Used.Micros))
		}
		for n, call := range ans.Message.Calls {
			out, err := a.use(c, tools, fmt.Sprintf("%s tool %d.%d", name, i, n+1), call)
			if err != nil {
				return res, err
			}
			ms = append(ms, model.Message{Role: "tool", For: call.ID, Text: cut(out, longest)})
		}
	}
	return res, pawl.Permanent(fmt.Errorf("%w: no result after %d requests", ErrLimit, rounds))
}

// use carries out one wish of the model. What goes wrong is told to the model.
func (a Agent) use(c *pawl.Ctx, tools map[string]Tool, name string, call model.Call) (string, error) {
	t, ok := tools[call.Tool]
	if !ok {
		return "There is no tool with this name.", nil
	}
	args := []byte(call.Args)
	if strings.TrimSpace(call.Args) == "" {
		args = []byte("{}")
	}
	if err := t.args.Check(args); err != nil {
		return "The arguments do not fit: " + err.Error(), nil
	}
	var opts []pawl.Option
	if t.once {
		opts = append(opts, pawl.Once())
	}
	type result struct {
		Tool string          `json:"tool"`
		Args json.RawMessage `json:"args"`
		Out  string          `json:"out,omitempty"`
		Err  string          `json:"err,omitempty"`
	}
	r, err := pawl.Do(c, name, func(k *pawl.Ctx) (result, error) {
		out, err := t.run(k, args)
		r := result{Tool: t.name, Args: args, Out: out}
		if err != nil {
			if pawl.IsPermanent(err) || k.Err() != nil || t.once && !pawl.IsNotDone(err) {
				return r, err
			}
			r.Err = err.Error()
		}
		return r, nil
	}, opts...)
	if err != nil {
		return "", err
	}
	if r.Err != "" {
		return "This did not work: " + r.Err, nil
	}
	return r.Out, nil
}

// clean drops results of tools at the beginning, whose question is no longer there. Services refuse them.
func clean(ms []model.Message) []model.Message {
	for len(ms) > 0 && ms[0].Role != "user" {
		ms = ms[1:]
	}
	return ms
}

func or(n, d int) int {
	if n > 0 {
		return n
	}
	return d
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n[the rest was left out]"
}
