// Package gclog captures shots from GSPro / GSPro Connect log files.
//
// This is the capture path for launch monitors GSPro connects to natively
// (Bushnell Launch Pro, Foresight devices): their traffic never crosses
// the Open Connect port, so the relay's proxy can't see it. GSPro Connect
// records every shot in its debug log (ConnectDebug.txt); tailing it is
// purely passive — it cannot affect gameplay by construction.
//
// Two extraction passes run over the appended text:
//
//  1. Embedded JSON objects (single-line or pretty-printed), classified
//     by the caller — covers Open Connect traffic mirrored into logs.
//  2. Foresight ball-data lines: VGPconnect.ForesightForm logs each shot
//     as a bare bracketed float array. Verified against a real Bushnell
//     Launch Pro ConnectDebug.txt (2026-07-09).
package gclog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

const (
	pollInterval = 500 * time.Millisecond
	// maxObjectSize bounds brace matching: an opening brace that hasn't
	// closed within this many bytes is treated as log noise, not JSON.
	maxObjectSize = 128 << 10
	// maxLine bounds line reassembly for the ball-array pass.
	maxLine   = 64 << 10
	readChunk = 64 << 10
)

// Event is one thing the tailer found in the log: either an embedded
// JSON object (JSON set) or a Foresight ball-data line (Ball set, Raw
// holding the source log line verbatim).
type Event struct {
	JSON []byte
	Ball *gspro.BallData
	Raw  []byte
}

// Tailer follows a log file and hands every complete embedded JSON object
// to the callback. It survives the file not existing yet, being truncated,
// or being replaced (GSPro wipes its log on every restart).
type Tailer struct {
	path    string
	onEvent func(Event)
	log     *slog.Logger

	offset int64
	ex     extractor
	lines  lineScanner

	// found/bytesRead are read by the status page from another goroutine.
	found     atomic.Bool
	bytesRead atomic.Int64
}

func NewTailer(path string, onEvent func(Event), log *slog.Logger) *Tailer {
	return &Tailer{path: path, onEvent: onEvent, log: log}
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
		t.lines.reset()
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
				t.onEvent(Event{JSON: obj})
			}
			for _, sh := range t.lines.feed(buf[:n]) {
				t.onEvent(sh)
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

// lineScanner reassembles complete lines from the byte stream and yields
// an Event for each Foresight ball-data line.
type lineScanner struct {
	pending []byte
}

func (l *lineScanner) reset() { l.pending = nil }

func (l *lineScanner) feed(data []byte) []Event {
	l.pending = append(l.pending, data...)
	var out []Event
	for {
		i := bytes.IndexByte(l.pending, '\n')
		if i < 0 {
			if len(l.pending) > maxLine {
				l.pending = l.pending[:0]
			}
			return out
		}
		line := bytes.TrimRight(l.pending[:i], "\r")
		if ball := parseBallLine(line); ball != nil {
			raw := make([]byte, len(line))
			copy(raw, line)
			out = append(out, Event{Ball: ball, Raw: raw})
		}
		l.pending = l.pending[i+1:]
	}
}

// parseBallLine recognizes GSPro Connect's ForesightForm shot line — a
// bracketed array of floats amid log prose:
//
//	... INFO VGPconnect.ForesightForm [(null)] - [85.03,7.87,-0.98,1002.0,3649.2,3509.0,15.93,0.0]
//
// Field order, verified against a real Bushnell Launch Pro log:
//
//	[BallSpeed, VLA, HLA, SideSpin, TotalSpin, BackSpin, SpinAxis, Carry]
//
// The spin triple proves it: TotalSpin² = BackSpin² + SideSpin² and
// SpinAxis = atan2(SideSpin, BackSpin) hold exactly on every sampled
// shot; the VLA slot is non-negative on every sample while the HLA slot
// swings both ways. Carry has been 0.0 on all samples (not provided).
func parseBallLine(line []byte) *gspro.BallData {
	rest := line
	for {
		open := bytes.IndexByte(rest, '[')
		if open < 0 {
			return nil
		}
		rest = rest[open+1:]
		end := bytes.IndexByte(rest, ']')
		if end < 0 {
			return nil
		}
		if b := parseBallArray(rest[:end]); b != nil {
			return b
		}
		rest = rest[end+1:] // "[1]", "[(null)]", timestamps: keep scanning
	}
}

func parseBallArray(inner []byte) *gspro.BallData {
	parts := bytes.Split(inner, []byte(","))
	if len(parts) < 7 {
		return nil
	}
	v := make([]float64, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(string(bytes.TrimSpace(p)), 64)
		if err != nil {
			return nil
		}
		v[i] = f
	}
	// Sanity gates: reject numeric arrays that can't be a golf shot.
	speed, vla, hla := v[0], v[1], v[2]
	if speed < 5 || speed > 250 || vla < -10 || vla > 90 || hla < -90 || hla > 90 {
		return nil
	}
	b := &gspro.BallData{
		Speed:     gspro.Flex(speed),
		VLA:       gspro.Flex(vla),
		HLA:       gspro.Flex(hla),
		SideSpin:  gspro.Flex(v[3]),
		TotalSpin: gspro.Flex(v[4]),
		BackSpin:  gspro.Flex(v[5]),
		SpinAxis:  gspro.Flex(v[6]),
	}
	if len(v) >= 8 {
		b.CarryDistance = gspro.Flex(v[7])
	}
	return b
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
