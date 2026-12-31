package pawl

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// File opens or creates a journal in one plain file, for one process at a time.
// Each change is one line with a checksum, written and synchronised before it
// counts. A line that was cut off by a crash is dropped when the file is opened.
//
// Everything is also held in memory, so use Prune, or the package sqlite when
// you keep many runs. A second process gets ErrInUse, after
// a second in which the first one could have ended.
func File(path string) (Journal, error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLock(lock)
	// A process that is just starting another one can leave its lock to it for a
	// moment, so a journal that was closed a moment ago can still look taken.
	for end := time.Now().Add(time.Second); err == nil && !ok && time.Now().Before(end); ok, err = tryLock(lock) {
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || !ok {
		_ = lock.Close()
		if err == nil {
			err = ErrInUse
		}
		return nil, err
	}
	j := &file{memory: newMemory(""), path: path, lock: lock}
	if err := j.open(); err != nil {
		_ = lock.Close()
		if j.f != nil {
			_ = j.f.Close()
		}
		return nil, err
	}
	return j, nil
}

type file struct {
	*memory
	path   string
	f      *os.File
	lock   *os.File
	size   int64
	broken error
}

func (j *file) open() (err error) {
	if j.f, err = os.OpenFile(j.path, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return err
	}
	b := bufio.NewReaderSize(j.f, 1<<20)
	for line := 1; ; line++ {
		text, err := b.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(text) == 0 {
			break
		}
		e, bad := readLine(text)
		if bad != nil {
			if _, more := b.Peek(1); more == nil {
				return fmt.Errorf("pawl: %s is damaged in line %d: %w", j.path, line, bad)
			}
			// the last line was cut off while it was written, so it never counted
			if err := j.f.Truncate(j.size); err != nil {
				return err
			}
			break
		}
		j.size += int64(len(text))
		j.apply(e)
	}
	if _, err := j.f.Seek(j.size, io.SeekStart); err != nil {
		return err
	}
	j.memory.log = j.append
	j.memory.shrink = j.rewrite
	if j.id == "" {
		if err := j.write(entry{ID: rand.Text()}); err != nil {
			return err
		}
		return syncDir(j.path)
	}
	return nil
}

func readLine(b []byte) (entry, error) {
	var e entry
	sum, body, ok := bytes.Cut(b, []byte(" "))
	if !ok || !bytes.HasSuffix(body, []byte("\n")) {
		return e, errors.New("the line is not complete")
	}
	body = body[:len(body)-1]
	if n, err := strconv.ParseUint(string(sum), 16, 32); err != nil || uint32(n) != crc32.ChecksumIEEE(body) {
		return e, errors.New("the checksum does not fit")
	}
	return e, json.Unmarshal(body, &e)
}

func makeLine(e entry) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(fmt.Appendf(nil, "%08x ", crc32.ChecksumIEEE(b)), append(b, '\n')...), nil
}

func (j *file) append(e entry) error {
	if j.broken != nil {
		return j.broken
	}
	b, err := makeLine(e)
	if err != nil {
		return err
	}
	if _, err = j.f.Write(b); err == nil {
		err = j.f.Sync()
	}
	if err != nil {
		// a half written line must not stand in front of the next one
		_, e2 := j.f.Seek(j.size, io.SeekStart)
		if e1 := j.f.Truncate(j.size); e1 != nil || e2 != nil {
			j.broken = fmt.Errorf("pawl: %s cannot be written any more: %w", j.path, err)
		}
		return err
	}
	j.size += int64(len(b))
	return nil
}

// rewrite writes what is left after Prune to a new file and puts it in place of the old one.
func (j *file) rewrite() error {
	tmp, err := os.CreateTemp(filepath.Dir(j.path), filepath.Base(j.path)+".new-")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	w, size := bufio.NewWriter(tmp), int64(0)
	put := func(e entry) {
		b, e1 := makeLine(e)
		if e1 == nil {
			_, e1 = w.Write(b)
		}
		size, err = size+int64(len(b)), errors.Join(err, e1)
	}
	put(entry{ID: j.id, Seq: j.seq, Marks: j.marks})
	for _, id := range j.order {
		h := j.runs[id].head
		put(entry{Create: &h})
	}
	for _, r := range j.all {
		put(entry{Recs: []Record{r}})
	}
	for _, id := range j.queue {
		ev := j.events[id]
		put(entry{Event: &ev.Event, Taken: ev.taken})
	}
	if err = errors.Join(err, w.Flush(), tmp.Sync()); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), j.path); err != nil {
		return err
	}
	keep = true
	_ = j.f.Close()
	j.f, j.size = tmp, size
	return syncDir(j.path)
}

func (j *file) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	j.closed = true
	return errors.Join(j.f.Close(), j.lock.Close())
}
