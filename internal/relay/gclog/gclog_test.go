package gclog

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func feedAll(t *testing.T, ex *extractor, chunks ...string) []string {
	t.Helper()
	var out []string
	for _, c := range chunks {
		for _, obj := range ex.feed([]byte(c)) {
			out = append(out, string(obj))
		}
	}
	return out
}

func TestExtractorSingleLine(t *testing.T) {
	var ex extractor
	got := feedAll(t, &ex,
		"2026-07-07 10:00:00.000 [INFO] Ball data received: {\"DeviceID\":\"BLP\",\"BallData\":{\"Speed\":150.1}}\n")
	if len(got) != 1 || !strings.Contains(got[0], `"Speed":150.1`) {
		t.Fatalf("got %q", got)
	}
}

func TestExtractorMultiLineJSON(t *testing.T) {
	var ex extractor
	got := feedAll(t, &ex,
		"10:00:01 [INFO] shot:\n{\n  \"BallData\": {\n    \"Speed\": 101.5\n  }\n}\ntrailing prose\n")
	if len(got) != 1 {
		t.Fatalf("expected 1 object, got %d: %q", len(got), got)
	}
	if !json.Valid([]byte(got[0])) {
		t.Fatalf("invalid JSON extracted: %q", got[0])
	}
}

func TestExtractorTornAcrossFeeds(t *testing.T) {
	var ex extractor
	got := feedAll(t, &ex,
		`prefix {"BallData":{"Spee`,
		`d":99.9},"Sho`,
		`tNumber":3} suffix`)
	if len(got) != 1 || !strings.Contains(got[0], `"ShotNumber":3`) {
		t.Fatalf("got %q", got)
	}
}

func TestExtractorMultipleObjectsOneFeed(t *testing.T) {
	var ex extractor
	got := feedAll(t, &ex,
		`a {"Code":201,"Player":{"Club":"PT"}} b {"BallData":{"Speed":88}} c`)
	if len(got) != 2 {
		t.Fatalf("expected 2 objects, got %d: %q", len(got), got)
	}
}

func TestExtractorBracesInsideStrings(t *testing.T) {
	var ex extractor
	got := feedAll(t, &ex,
		`{"Message":"weird {brace} and \" quote","Code":200}`)
	if len(got) != 1 {
		t.Fatalf("got %q", got)
	}
}

func TestExtractorStrayBraceProse(t *testing.T) {
	var ex extractor
	// A '{' in prose that never forms JSON must not swallow the real
	// object that follows it.
	got := feedAll(t, &ex,
		"config { mode=wifi } loaded\n",
		`{"BallData":{"Speed":120}}`+"\n")
	if len(got) != 1 || !strings.Contains(got[0], "BallData") {
		t.Fatalf("got %q", got)
	}
}

func TestExtractorGiantGarbageBounded(t *testing.T) {
	var ex extractor
	// An unclosed brace followed by megabytes of noise must not grow the
	// pending buffer forever, and real JSON afterwards must still parse.
	junk := "{" + strings.Repeat("x", maxObjectSize+1024)
	got := feedAll(t, &ex, junk, `{"BallData":{"Speed":115}}`)
	if len(got) != 1 {
		t.Fatalf("expected recovery after garbage, got %q", got)
	}
}

func TestTailerLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gspro.log")

	var mu sync.Mutex
	var got []string
	tl := NewTailer(path, func(raw []byte) {
		mu.Lock()
		got = append(got, string(raw))
		mu.Unlock()
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go tl.Run(t.Context())

	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}

	// File doesn't exist yet: tailer waits.
	if tl.FileFound() {
		t.Fatal("file reported found before creation")
	}

	// Create with pre-existing content: history must be skipped.
	if err := os.WriteFile(path, []byte(`old {"BallData":{"Speed":1}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor("file found", tl.FileFound)
	time.Sleep(3 * pollInterval) // give it polls to (wrongly) emit history
	if count() != 0 {
		t.Fatalf("history was captured: %v", got)
	}

	// Append: new content captured.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`shot {"BallData":{"Speed":150.2}}` + "\n")
	f.Close()
	waitFor("appended shot", func() bool { return count() == 1 })

	// Truncate + rewrite (GSPro restart): the whole new file is read.
	if err := os.WriteFile(path, []byte(`fresh {"BallData":{"Speed":98.7}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor("post-truncation shot", func() bool { return count() == 2 })

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got[0], "150.2") || !strings.Contains(got[1], "98.7") {
		t.Fatalf("wrong captures: %v", got)
	}
}
