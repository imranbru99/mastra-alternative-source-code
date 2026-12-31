package pawl_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/journaltest"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/sqlite"
)

func TestMemory(t *testing.T) {
	journaltest.Run(t, func(*testing.T) pawl.Journal { return pawl.Memory() })
}

func openFile(t testing.TB, path string) pawl.Journal {
	t.Helper()
	j, err := pawl.File(path)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func openSQL(t testing.TB, path string) pawl.Journal {
	t.Helper()
	j, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestFile(t *testing.T) {
	journaltest.Run(t, func(t *testing.T) pawl.Journal { return openFile(t, filepath.Join(t.TempDir(), "j")) })
}

func TestSQLite(t *testing.T) {
	journaltest.Run(t, func(t *testing.T) pawl.Journal { return openSQL(t, filepath.Join(t.TempDir(), "50% #1?.db")) })
}

func TestFileIsForOneProcess(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	j := openFile(t, p)
	if _, err := pawl.File(p); !errors.Is(err, pawl.ErrInUse) {
		t.Fatalf("got %v", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = j.Close() })
	_ = openFile(t, p).Close() // waits for a moment
}

// A file that was cut off anywhere has to open with a beginning of what was in it.
func TestFileCutOffAnywhere(t *testing.T) {
	dir := t.TempDir()
	j := openFile(t, filepath.Join(dir, "j"))
	for _, id := range []string{"a", "b", "c"} {
		if _, _, err := j.Create(t.Context(), pawl.Run{ID: id, Workflow: "w", Status: pawl.Open}, []pawl.Record{{Kind: pawl.RunStarted, Text: "ä\n"}, {Kind: pawl.Note}}); err != nil {
			t.Fatal(err)
		}
	}
	_ = j.Close()
	whole, _ := os.ReadFile(filepath.Join(dir, "j"))
	first := bytes.IndexByte(whole, '\n') + 1
	for n := first; n <= len(whole); n++ {
		p := filepath.Join(dir, "cut")
		if err := os.WriteFile(p, whole[:n], 0o600); err != nil {
			t.Fatal(err)
		}
		j := openFile(t, p)
		rs, _ := j.List(t.Context(), pawl.Filter{})
		if want := bytes.Count(whole[first:n], []byte("\n")); len(rs) != want {
			t.Fatalf("cut at %d: %d runs, want %d", n, len(rs), want)
		}
		if _, _, err := j.Create(t.Context(), pawl.Run{ID: "new", Status: pawl.Open}, []pawl.Record{{Kind: pawl.RunStarted}}); err != nil {
			t.Fatal(err)
		}
		_ = j.Close()
		_ = openFile(t, p).Close()
	}
	// damage in the middle is not hidden
	bad := bytes.Clone(whole)
	bad[first+30] ^= 1
	p := filepath.Join(dir, "bad")
	_ = os.WriteFile(p, bad, 0o600)
	if _, err := pawl.File(p); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("got %v", err)
	}
}

func TestPrunedFileOpensAgain(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j")
	w := pawl.Define("small", 1, "", pawl.Step("a", func(c *pawl.Ctx, n int) (int, error) { return n + 1, nil }))
	j := openFile(t, p)
	id := j.ID()
	e := work(t, j, pawl.Options{}, w)
	for range 5 {
		r, _ := w.Start(t.Context(), e, 1)
		wait(t, e, w, r)
	}
	if _, err := e.Send(t.Context(), "e1", "x", "y", 1); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(p)
	n, err := e.Prune(t.Context(), later())
	if n != 5 || err != nil {
		t.Fatal(n, err)
	}
	r, _ := w.Start(t.Context(), e, 1)
	wait(t, e, w, r)
	after, _ := os.Stat(p)
	if after.Size() >= before.Size() {
		t.Error("the file did not shrink")
	}
	stop(e)
	_ = j.Close()
	j = openFile(t, p)
	defer j.Close()
	rs, _ := j.List(t.Context(), pawl.Filter{})
	fresh, _ := pawl.New(j, pawl.Options{}).Send(t.Context(), "e1", "x", "y", 1)
	if len(rs) != 1 || j.ID() != id || fresh {
		t.Fatal(rs, j.ID() == id, fresh)
	}
}

func sqlOpen(path string) (pawl.Journal, error) { return sqlite.Open(path) }
