package spool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
)

func mustEnv(t *testing.T, kind event.Kind, seq uint64) event.Envelope {
	t.Helper()
	e, err := event.New(kind, seq, "dev", "conn", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAppendBatchAck(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var want []string
	for i := range 5 {
		e := mustEnv(t, event.KindShot, uint64(i))
		want = append(want, e.ID)
		if err := s.Append(e); err != nil {
			t.Fatal(err)
		}
	}

	batch, ack, err := s.NextBatch(3)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 3 || batch[0].ID != want[0] || batch[2].ID != want[2] {
		t.Fatalf("bad first batch: %d events", len(batch))
	}
	if err := ack(); err != nil {
		t.Fatal(err)
	}

	batch, ack, err = s.NextBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 || batch[0].ID != want[3] || batch[1].ID != want[4] {
		t.Fatalf("bad second batch: %+v", batch)
	}
	if err := ack(); err != nil {
		t.Fatal(err)
	}

	batch, _, err = s.NextBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 0 {
		t.Fatalf("expected drained spool, got %d", len(batch))
	}
}

// Unacked batches are re-delivered after restart (at-least-once).
func TestRedeliveryWithoutAck(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := mustEnv(t, event.KindShot, 1)
	if err := s.Append(e); err != nil {
		t.Fatal(err)
	}
	if batch, _, _ := s.NextBatch(10); len(batch) != 1 {
		t.Fatal("expected 1 event")
	}
	// No ack; simulate restart.
	s.Close()
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	batch, _, _ := s2.NextBatch(10)
	if len(batch) != 1 || batch[0].ID != e.ID {
		t.Fatalf("expected redelivery, got %+v", batch)
	}
}

func TestTornTailLineHealedOnOpen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	good := mustEnv(t, event.KindShot, 1)
	if err := s.Append(good); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash mid-write: raw partial JSON with no newline.
	segs, _ := s.segments()
	f, err := os.OpenFile(filepath.Join(dir, segs[len(segs)-1]), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"id":"torn`)
	f.Close()
	s.Close()

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	after := mustEnv(t, event.KindShot, 2)
	if err := s2.Append(after); err != nil {
		t.Fatal(err)
	}
	batch, _, err := s2.NextBatch(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 || batch[0].ID != good.ID || batch[1].ID != after.ID {
		t.Fatalf("want [good, after], got %d events", len(batch))
	}
	if s2.BadLines() != 1 {
		t.Fatalf("want 1 bad line, got %d", s2.BadLines())
	}
}

func TestPruneAcrossSegments(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Force multiple segments by exceeding the roll threshold with big raw payloads.
	big := make([]byte, maxSegBytes/2)
	for i := range big {
		big[i] = 'a'
	}
	rawJSON := append(append([]byte(`{"pad":"`), big...), []byte(`"}`)...)
	var ids []string
	for i := range 6 {
		e, err := event.New(event.KindShot, uint64(i), "dev", "conn", nil, rawJSON)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
		if err := s.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	segsBefore, _ := s.segments()
	if len(segsBefore) < 3 {
		t.Fatalf("expected multiple segments, got %d", len(segsBefore))
	}

	var got []string
	for {
		batch, ack, err := s.NextBatch(2)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			break
		}
		for _, e := range batch {
			got = append(got, e.ID)
		}
		if err := ack(); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 6 {
		t.Fatalf("got %d events, want 6", len(got))
	}
	for i := range got {
		if got[i] != ids[i] {
			t.Fatalf("order mismatch at %d", i)
		}
	}
	segsAfter, _ := s.segments()
	if len(segsAfter) != 1 {
		t.Fatalf("expected only active segment to remain, got %v", segsAfter)
	}
	if s.PendingBytes() != 0 {
		t.Fatalf("expected 0 pending bytes, got %d", s.PendingBytes())
	}
}
