// Package spool is a disk-backed, append-only queue of event envelopes:
// JSONL segment files plus a cursor file recording what the server has
// acknowledged. Segments that are fully acknowledged are deleted.
//
// The format is deliberately human-inspectable (one JSON envelope per
// line) and doubles as the input format for `simcap-replay -as-relay`.
package spool

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
)

const (
	segPrefix   = "segment-"
	segSuffix   = ".jsonl"
	cursorFile  = "cursor.json"
	maxSegBytes = 1 << 20 // roll at 1 MB
	maxSegAge   = time.Hour
)

type cursor struct {
	Segment string `json:"segment"`
	Offset  int64  `json:"offset"`
}

// Spool is safe for concurrent use. NextBatch/ack are intended for a
// single consumer (the shipper).
type Spool struct {
	dir string

	mu        sync.Mutex
	seg       *os.File
	segName   string
	segSize   int64
	segOpened time.Time
	badLines  int64

	notify chan struct{}
}

func Open(dir string) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Spool{dir: dir, notify: make(chan struct{}, 1)}
	// Reopen the newest segment for appending; heal a torn tail line
	// (crash mid-write) by terminating it so subsequent appends start
	// on a fresh line. The torn line is skipped (and counted) on read.
	segs, err := s.segments()
	if err != nil {
		return nil, err
	}
	if len(segs) > 0 {
		name := segs[len(segs)-1]
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if st.Size() > 0 {
			buf := make([]byte, 1)
			if _, err := f.ReadAt(buf, st.Size()-1); err == nil && buf[0] != '\n' {
				if _, err := f.Write([]byte("\n")); err != nil {
					f.Close()
					return nil, err
				}
			}
		}
		s.seg, s.segName, s.segOpened = f, name, time.Now()
		if st2, err := f.Stat(); err == nil {
			s.segSize = st2.Size()
		}
	}
	return s, nil
}

// Notify returns a channel that receives a signal after each append.
func (s *Spool) Notify() <-chan struct{} { return s.notify }

// BadLines reports how many unparseable lines have been skipped.
func (s *Spool) BadLines() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.badLines
}

// Append durably writes one envelope (fsync — event rates are trivial).
func (s *Spool) Append(e event.Envelope) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.rollIfNeededLocked(int64(len(line))); err != nil {
		return err
	}
	if _, err := s.seg.Write(line); err != nil {
		return err
	}
	if err := s.seg.Sync(); err != nil {
		return err
	}
	s.segSize += int64(len(line))
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return nil
}

func (s *Spool) rollIfNeededLocked(incoming int64) error {
	if s.seg != nil && s.segSize+incoming <= maxSegBytes && time.Since(s.segOpened) < maxSegAge {
		return nil
	}
	if s.seg != nil {
		s.seg.Close()
	}
	name := segPrefix + event.NewID() + segSuffix
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	s.seg, s.segName, s.segSize, s.segOpened = f, name, 0, time.Now()
	return nil
}

// NextBatch returns up to max unacknowledged envelopes and an ack func
// that persists the new cursor and prunes fully-acknowledged segments.
// An empty batch means the spool is drained.
func (s *Spool) NextBatch(max int) ([]event.Envelope, func() error, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.readCursor()
	if err != nil {
		return nil, nil, err
	}
	segs, err := s.segments()
	if err != nil {
		return nil, nil, err
	}
	// Position the cursor at the first segment at or after its recorded
	// one (the recorded segment may have been pruned).
	idx := 0
	if cur.Segment != "" {
		idx = sort.SearchStrings(segs, cur.Segment)
		if idx == len(segs) || segs[idx] != cur.Segment {
			cur = cursor{}
			if idx < len(segs) {
				cur = cursor{Segment: segs[idx]}
			}
		}
	}

	var batch []event.Envelope
	pos := cur
	for ; idx < len(segs) && len(batch) < max; idx++ {
		name := segs[idx]
		off := int64(0)
		if name == pos.Segment {
			off = pos.Offset
		}
		n, envs, badLines, err := s.readSegment(name, off, max-len(batch))
		if err != nil {
			return nil, nil, err
		}
		s.badLines += badLines
		batch = append(batch, envs...)
		pos = cursor{Segment: name, Offset: off + n}
		// Stop at the active segment even if not full — bytes beyond
		// what we read may still be arriving.
		if name == s.segName && len(batch) < max {
			break
		}
	}

	ack := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.writeCursor(pos); err != nil {
			return err
		}
		return s.pruneLocked(pos)
	}
	return batch, ack, nil
}

// PendingBytes reports unacknowledged bytes across all segments.
func (s *Spool) PendingBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.readCursor()
	if err != nil {
		return -1
	}
	segs, err := s.segments()
	if err != nil {
		return -1
	}
	var total int64
	for _, name := range segs {
		st, err := os.Stat(filepath.Join(s.dir, name))
		if err != nil {
			continue
		}
		size := st.Size()
		if name == cur.Segment {
			size -= cur.Offset
		} else if name < cur.Segment {
			continue
		}
		if size > 0 {
			total += size
		}
	}
	return total
}

func (s *Spool) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seg != nil {
		return s.seg.Close()
	}
	return nil
}

// readSegment reads complete lines from name starting at off, returning
// bytes consumed, decoded envelopes, and the count of skipped bad lines.
func (s *Spool) readSegment(name string, off int64, max int) (int64, []event.Envelope, int64, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if err != nil {
		return 0, nil, 0, err
	}
	defer f.Close()
	if _, err := f.Seek(off, 0); err != nil {
		return 0, nil, 0, err
	}
	var (
		consumed int64
		envs     []event.Envelope
		bad      int64
	)
	br := bufio.NewReader(f)
	for len(envs) < max {
		line, err := br.ReadBytes('\n')
		if err != nil {
			// Incomplete tail line: leave it for the next pass
			// (or, if the segment is sealed, it was torn by a
			// crash and healing added a newline already).
			break
		}
		consumed += int64(len(line))
		var e event.Envelope
		if uerr := json.Unmarshal(line, &e); uerr != nil || e.ID == "" {
			bad++
			continue
		}
		envs = append(envs, e)
	}
	return consumed, envs, bad, nil
}

func (s *Spool) segments() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), segPrefix) && strings.HasSuffix(e.Name(), segSuffix) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out) // ULID names sort chronologically
	return out, nil
}

func (s *Spool) readCursor() (cursor, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, cursorFile))
	if os.IsNotExist(err) {
		return cursor{}, nil
	}
	if err != nil {
		return cursor{}, err
	}
	var c cursor
	if err := json.Unmarshal(b, &c); err != nil {
		// A corrupt cursor re-ships from the start; the server
		// dedupes, so this is safe.
		return cursor{}, nil
	}
	return c, nil
}

func (s *Spool) writeCursor(c cursor) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, cursorFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, cursorFile))
}

// pruneLocked deletes segments strictly before the cursor segment, and the
// cursor segment itself when fully consumed and no longer active.
func (s *Spool) pruneLocked(c cursor) error {
	segs, err := s.segments()
	if err != nil {
		return err
	}
	for _, name := range segs {
		if c.Segment == "" || name > c.Segment || name == s.segName {
			continue
		}
		if name == c.Segment {
			st, err := os.Stat(filepath.Join(s.dir, name))
			if err != nil || st.Size() > c.Offset {
				continue
			}
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
			return err
		}
	}
	return nil
}
