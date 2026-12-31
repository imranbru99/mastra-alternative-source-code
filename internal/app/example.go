package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/internal/platform"
	"github.com/imranbru99/mastra-alternative-source-code/internal/shop"
)

const exampleName = "Seed and tea shop"

// runExample keeps the example shop of the demo running as a program of its own.
// The first time, it is killed while a parcel is being packed, so that there is
// a real crash to look at.
func (s *service) runExample(bg context.Context) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Join(s.a.Cfg.DataDir, "example")
	_, port, err := net.SplitHostPort(s.a.Cfg.Addr)
	if err != nil {
		return
	}
	for bg.Err() == nil {
		p, _ := s.a.DB.One("SELECT p.* FROM programs p JOIN workspaces w ON w.id=p.workspace_id WHERE p.name=? AND w.name='Demo workspace' AND p.revoked_at=0 ORDER BY p.id LIMIT 1", exampleName)
		if p == nil {
			nap(bg, time.Second)
			continue
		}
		key := "pawl_" + p.S("key_id") + "_" + s.a.Open(p.S("secret"))
		crash := filepath.Join(dir, "crashed-once")
		_, err := os.Stat(crash)
		began := time.Now()
		s.playShop(bg, exe, shop.Options{Dir: dir, URL: "http://127.0.0.1:" + port, Key: key}, err != nil, crash)
		if time.Since(began) < 5*time.Second {
			nap(bg, 5*time.Second)
		}
		nap(bg, 1500*time.Millisecond)
	}
}

func nap(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (s *service) playShop(bg context.Context, exe string, o shop.Options, kill bool, mark string) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	c := exec.CommandContext(ctx, exe, shop.ChildArg)
	c.Env = []string{"TZ=UTC"} // nothing of the server
	if root := os.Getenv("SystemRoot"); root != "" {
		c.Env = append(c.Env, "SystemRoot="+root)
	}
	c.Stderr = os.Stderr
	in, err1 := c.StdinPipe()
	out, err2 := c.StdoutPipe()
	if err1 != nil || err2 != nil || c.Start() != nil {
		slog.Warn("the example shop does not start")
		return
	}
	b, _ := json.Marshal(o)
	_, _ = in.Write(append(b, '\n'))
	r := bufio.NewScanner(out)
	for r.Scan() {
		if kill && r.Text() == "pack 1044" {
			kill = false
			if os.WriteFile(mark, nil, 0o600) == nil {
				nap(bg, 300*time.Millisecond)
				slog.Info("demo: the example shop is killed while it packs a parcel")
				_ = c.Process.Kill()
			}
		}
	}
	_, _ = io.Copy(io.Discard, out)
	_ = c.Wait()
}

// Seed fills the demo workspace. The runs are not seeded, they come from the example shop.
func Seed(a *platform.App, ws, owner int64) error {
	s := &service{a: a, bells: map[int64]chan struct{}{}}
	for _, r := range []Row{
		{"name": "Every failed run", "kind": "failed", "amount": 0, "flow": "", "who": "editor", "mail": 1},
		{"name": "Model costs more than a cent", "kind": "expensive", "amount": 1, "flow": "letter", "who": "manager", "mail": 0},
		{"name": "An order takes longer than 2 s of work", "kind": "slow", "amount": 2, "flow": "order", "who": "manager", "mail": 0},
		{"name": "Nobody answers for a day", "kind": "unanswered", "amount": 1440, "flow": "", "who": "manager", "mail": 1},
		{"name": "Nothing moves for an hour", "kind": "stuck", "amount": 60, "flow": "", "who": "manager", "mail": 1},
	} {
		r["workspace_id"], r["created_by"], r["created_at"], r["active"] = ws, owner, platform.Now(), 1
		if _, err := a.DB.Insert("alarm_rules", r); err != nil {
			return err
		}
	}
	for _, r := range []Row{
		{"name": "Carrier without a tariff", "flow": "order", "step": "parcels/label", "words": "no tariff", "advice": "The carrier does not go to this country at the price of the shop.\n\n1. Ask the forwarding desk for a price by letter post.\n2. If the customer agrees, create the order again with the country NL and the full address in the note.\n3. If not, nothing is left to do: the money was paid back and the goods are on the shelf."},
		{"name": "Payment with an unknown outcome", "flow": "order", "step": "charge", "words": "", "advice": "Look for the order number in the list of the payment service. If it is there, choose “It had worked”. If it is not there after ten minutes, choose “Do it again”."},
	} {
		r["workspace_id"], r["created_by"], r["created_at"] = ws, owner, platform.Now()
		if _, err := a.DB.Insert("runbooks", r); err != nil {
			return err
		}
	}
	_, _, err := s.addProgram(ws, owner, exampleName)
	return err
}
