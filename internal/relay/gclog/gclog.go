// Package gclog captures shots from GSPro / GSPro Connect log files.
//
// This is the capture path for launch monitors GSPro connects to natively
// (Bushnell Launch Pro, Foresight devices): their traffic never crosses
// the Open Connect port, so the relay's proxy can't see it. GSPro Connect
// renders every shot's ball data regardless of how the LM is attached, and
// its log files record that traffic; tailing them is purely passive — it
// cannot affect gameplay by construction.
//
// The extractor is deliberately format-agnostic: it scans appended log
// text for embedded JSON objects (single-line or pretty-printed) and lets
// the caller decide which ones are shots. Exact log shapes for native
// Foresight connections are verified on sim day against a captured sample.
package gclog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

const (
	pollInterval = 500 * time.Millisecond
	// maxObjectSize bounds brace matching: an opening brace that hasn't
	// closed within this many bytes is treated as log noise, not JSON.
	maxObjectSize = 128 << 10
	readChunk     = 64 << 10
)

// Tailer follows a log file and hands every complete embedded JSON object
// to the callback. It survives the file not existing yet, being truncated,
// or being replaced (GSPro wipes its log on every restart).
type Tailer struct {
	path   string
	onJSON func(raw []byte)
	log    *slog.Logger

	offset int64
	ex     extractor

	// found/bytesRead are read by the status page from another goroutine.
	found     atomic.Bool
	bytesRead atomic.Int64
}

func NewTailer(path string, onJSON func(raw []byte), log *slog.Logger) *Tailer {
	return &Tailer{path: path, onJSON: onJSON, log: log}
}

// FileFound reports whether the last poll saw the file on disk.
func (t *Tailer) FileFound() bool { return t.found.Load() }

// BytesRead reports how much appended log text has been consumed —
// the "is the file even growing?" diagnostic when no shots capture.
func (t *Tailer) BytesRead() int64 { return t.bytesRead.Load() }

// Run polls until ctx is cancelled. The first time the file is seen it
// starts at EOF — history predates the relay and GSPro wipes the log per
// restart, so replaying it would re-capture stale shots.
func (t *Tailer) Run(ctx context.Context) {
	first := true
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		t.poll(&first)
	}
}

func (t *Tailer) poll(first *bool) {
	fi, err := os.Stat(t.path)
	if err != nil {
		if t.found.Swap(false) {
			t.log.Info("gspro log disappeared, waiting for it to return", "path", t.path)
		}
		return
	}
	if !t.found.Swap(true) {
		t.log.Info("tailing gspro log", "path", t.path)
	}
	size := fi.Size()
	if *first {
		*first = false
		t.offset = size
		return
	}
	if size < t.offset {
		// Truncated or replaced: new log, read it from the top.
		t.log.Info("gspro log truncated (GSPro restart?), following new file", "path", t.path)
		t.offset = 0
		t.ex.reset()
	}
	if size == t.offset {
		return
	}
	f, err := os.Open(t.path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return
	}
	buf := make([]byte, readChunk)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			t.offset += int64(n)
			t.bytesRead.Add(int64(n))
			for _, obj := range t.ex.feed(buf[:n]) {
				t.onJSON(obj)
			}
		}
		if err != nil {
			return
		}
	}
}

// extractor accumulates arbitrary log text and yields each complete
// top-level JSON object embedded in it. Objects may span reads and lines.
type extractor struct {
	pending []byte
}

func (e *extractor) reset() { e.pending = nil }

// feed appends data and returns any newly completed JSON objects.
func (e *extractor) feed(data []byte) [][]byte {
	e.pending = append(e.pending, data...)
	var out [][]byte
	for {
		start := bytes.IndexByte(e.pending, '{')
		if start < 0 {
			// No candidate object; keep nothing.
			e.pending = e.pending[:0]
			return out
		}
		end, complete := matchBraces(e.pending[start:])
		if !complete {
			if len(e.pending)-start > maxObjectSize {
				// Log noise, not JSON: skip this brace and rescan.
				e.pending = e.pending[start+1:]
				continue
			}
			// Await more data; discard the prefix before the brace.
			e.pending = e.pending[start:]
			return out
		}
		candidate := e.pending[start : start+end]
		rest := e.pending[start+end:]
		if json.Valid(candidate) {
			obj := make([]byte, len(candidate))
			copy(obj, candidate)
			out = append(out, obj)
			e.pending = append(e.pending[:0], rest...)
		} else {
			// A stray '{' in prose swallowed real text; step past it.
			e.pending = e.pending[start+1:]
		}
	}
}

// matchBraces returns the length of the balanced-brace span starting at
// b[0] (which must be '{'), tracking JSON strings and escapes so braces
// inside quotes don't count. complete is false if the span hasn't closed.
func matchBraces(b []byte) (end int, complete bool) {
	depth := 0
	inStr := false
	esc := false
	for i, c := range b {
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}
