// Package wire is what a program and the studio say to each other. The package
// pawl/studio speaks it on the side of the program, internal/app on the other.
package wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// Version of the protocol.
const Version = 1

// Addresses of the studio.
const (
	HelloPath   = "/link/v1/hello"
	RecordsPath = "/link/v1/records"
	WaitPath    = "/link/v1/wait"
	ReplyPath   = "/link/v1/reply"
)

// Headers. The secret itself never travels.
const (
	HeadKey   = "Pawl-Key"
	HeadTime  = "Pawl-Time"
	HeadNonce = "Pawl-Nonce"
	HeadSign  = "Pawl-Sign"
)

// Limits in bytes.
const (
	MaxBody  = 4 << 20
	MaxBatch = 1 << 20
	MaxData  = 64 << 10
)

// Codes of refusals.
const (
	CodeClock   = "clock"   // the clocks are too far apart, Now has the time of the studio
	CodeRevoked = "revoked" // the key was taken back
	CodeReplay  = "replay"  // the request was seen before
	CodeCursor  = "cursor"  // the records do not follow on what the studio has, Cursor says where to go on
	CodeQuota   = "quota"   // the plan is used up, the records are wanted later
	CodeForm    = "form"    // the request cannot be read
	CodeBusy    = "busy"    // try again later
)

// Skew is how far the clocks may be apart.
const Skew = 5 * time.Minute

// Hello introduces a program.
type Hello struct {
	Protocol int          `json:"protocol"`
	Journal  string       `json:"journal"`
	Program  string       `json:"program"`
	Host     string       `json:"host,omitempty"`
	Offers   []string     `json:"offers"` // the kinds of requests that the program carries out
	Flows    []pawl.Graph `json:"flows"`
}

// Batch brings records. After is the number of the last one before them.
type Batch struct {
	Journal string        `json:"journal"`
	After   int64         `json:"after"`
	Records []pawl.Record `json:"records"`
}

// Wait asks for requests and is answered when there are some, or after a while.
type Wait struct {
	Journal string `json:"journal"`
	Seconds int    `json:"seconds"`
}

// Kinds of requests.
const (
	Start   = "start"
	Answer  = "answer"
	Resolve = "resolve"
	Stop    = "stop"
	Repeat  = "repeat"
)

// Request is a wish of a person in the studio. It can come twice with the same ID.
type Request struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Workflow string          `json:"workflow,omitempty"`
	Run      string          `json:"run,omitempty"`
	Path     string          `json:"path,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Do       string          `json:"do,omitempty"`
	Undo     bool            `json:"undo,omitempty"`
	Text     string          `json:"text,omitempty"`
	By       string          `json:"by"`
}

// Reply says what has become of a request.
type Reply struct {
	Journal string `json:"journal"`
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Text    string `json:"text,omitempty"`
	Run     string `json:"run,omitempty"`
}

// Back is every answer of the studio.
type Back struct {
	Code     string    `json:"code,omitempty"`
	Text     string    `json:"text,omitempty"`
	Now      time.Time `json:"now"`
	Cursor   int64     `json:"cursor"`
	Requests []Request `json:"requests,omitempty"`
}

// Key is what a person copies from the studio into the program.
type Key struct{ ID, Secret string }

// ParseKey reads a key.
func ParseKey(s string) (Key, error) {
	p := strings.Split(strings.TrimSpace(s), "_")
	if len(p) != 3 || p[0] != "pawl" || len(p[1]) != 16 || len(p[2]) != 64 {
		return Key{}, errors.New("the key of the studio is not complete")
	}
	return Key{p[1], p[2]}, nil
}

func (k Key) String() string { return "pawl_" + k.ID + "_" + k.Secret }

func mac(secret string, parts ...string) string {
	h := hmac.New(sha256.New, []byte(secret))
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s\n", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// SignRequest signs what the program sends.
func SignRequest(secret, path, at, nonce string, body []byte) string {
	return mac(secret, "request", path, at, nonce, sum(body))
}

// SignBack signs the answer to the request with this nonce, so that nobody else can answer it.
func SignBack(secret, nonce string, status int, body []byte) string {
	return mac(secret, "back", nonce, fmt.Sprint(status), sum(body))
}

// Same compares signatures.
func Same(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// Trim makes a record ready to leave the program: secrets are replaced and long values are cut.
func Trim(r pawl.Record) pawl.Record {
	r.Data, r.Hide, r.Once = r.Shown(), nil, ""
	if len(r.Data) > MaxData {
		r.Data = Cut(r.Data)
	}
	if r.Wait != nil && r.Wait.Secret {
		w := *r.Wait
		w.Key = pawl.Hidden
		r.Wait = &w
	}
	return r
}

type cut struct {
	Bytes int    `json:"$cut"`
	Begin string `json:"begin"`
}

// Cut keeps the beginning of a long value.
func Cut(b json.RawMessage) json.RawMessage {
	out, _ := json.Marshal(cut{len(b), strings.ToValidUTF8(string(b[:min(len(b), 2000)]), "")})
	return out
}

// IsCut reports whether only the beginning of a value has come, and how long it was.
func IsCut(b json.RawMessage) (begin string, bytes int, ok bool) {
	var c cut
	if !strings.HasPrefix(string(b), `{"$cut":`) || json.Unmarshal(b, &c) != nil || c.Bytes == 0 {
		return "", 0, false
	}
	return c.Begin, c.Bytes, true
}
