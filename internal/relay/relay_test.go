package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro/gsprotest"
)

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// readSpool decodes every envelope currently on disk in dir.
func readSpool(t *testing.T, dir string) []event.Envelope {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "segment-") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []event.Envelope
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var env event.Envelope
			if json.Unmarshal(sc.Bytes(), &env) == nil && env.ID != "" {
				out = append(out, env)
			}
		}
		f.Close()
	}
	return out
}

func spoolEvents(t *testing.T, dir string, kind event.Kind) []event.Envelope {
	var out []event.Envelope
	for _, e := range readSpool(t, dir) {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func startRelay(t *testing.T, gsproAddr, serverURL string) (addr, spoolDir string) {
	t.Helper()
	spoolDir = t.TempDir()
	cfg := DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.GSProAddr = gsproAddr
	cfg.SpoolDir = spoolDir
	cfg.StatusAddr = "" // no status page in tests
	cfg.ServerURL = serverURL
	cfg.APIKey = "test-key"

	r, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("relay did not shut down")
		}
	})
	return r.BoundAddr().String(), spoolDir
}

// TestTransparency is the contract test: everything the LM sends reaches
// GSPro byte-identically (including garbage), and everything GSPro sends
// reaches the LM byte-identically, while shots and 201s are captured.
func TestTransparency(t *testing.T) {
	gs, err := gsprotest.NewFakeGSPro(true)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()
	addr, spoolDir := startRelay(t, gs.Addr(), "")

	lm, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()

	if err := lm.SendShot(1, 150.2); err != nil {
		t.Fatal(err)
	}
	if err := lm.SendHeartbeat(); err != nil {
		t.Fatal(err)
	}
	if err := lm.SendRaw([]byte(")(*& this is not json &*()")); err != nil {
		t.Fatal(err)
	}
	if err := lm.SendShot(2, 101.7); err != nil {
		t.Fatal(err)
	}

	eventually(t, "GSPro to receive all LM bytes", func() bool {
		return bytes.Equal(gs.Received(), lm.Sent())
	})

	// Player info flows back and is captured; next shot carries the club.
	if err := gs.Send(gspro.Response{Code: 201, Message: "GSPro Player Information",
		Player: &gspro.Player{Handed: "RH", Club: "DR"}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "LM to receive all GSPro bytes", func() bool {
		return len(lm.Responses()) > 0 && bytes.Equal(lm.Responses(), gs.Sent())
	})
	if err := lm.SendShot(3, 148.8); err != nil {
		t.Fatal(err)
	}

	eventually(t, "3 shots captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 3
	})
	shots := spoolEvents(t, spoolDir, event.KindShot)
	var d0, d2 event.ShotData
	if err := json.Unmarshal(shots[0].Data, &d0); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(shots[2].Data, &d2); err != nil {
		t.Fatal(err)
	}
	if d0.ShotNumber != 1 || float64(d0.Ball.Speed) != 150.2 || d0.GSProClub != "" {
		t.Fatalf("bad first shot: %+v", d0)
	}
	if d2.ShotNumber != 3 || d2.GSProClub != "DR" || d2.Handed != "RH" {
		t.Fatalf("third shot missing player context: %+v", d2)
	}
	if shots[0].DeviceID != "FakeLM" || shots[0].Raw == nil {
		t.Fatalf("missing device/raw on shot: %+v", shots[0])
	}
	if got := spoolEvents(t, spoolDir, event.KindPlayerInfo); len(got) != 1 {
		t.Fatalf("want 1 player_info event, got %d", len(got))
	}
	// Sequence numbers must be strictly increasing.
	all := readSpool(t, spoolDir)
	for i := 1; i < len(all); i++ {
		if all[i].Seq <= all[i-1].Seq {
			t.Fatalf("seq not increasing at %d", i)
		}
	}
}

// TestServerOutage: shots keep spooling while the server is down and drain
// exactly once when it recovers.
func TestServerOutage(t *testing.T) {
	var (
		mu      sync.Mutex
		healthy bool
		gotIDs  []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !healthy {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var b event.Batch
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, e := range b.Events {
			gotIDs = append(gotIDs, e.ID)
		}
		_ = json.NewEncoder(w).Encode(event.BatchResponse{Accepted: len(b.Events)})
	}))
	defer srv.Close()

	gs, err := gsprotest.NewFakeGSPro(true)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()

	addr, spoolDir := startRelay(t, gs.Addr(), srv.URL)

	lm, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()

	for i := 1; i <= 5; i++ {
		if err := lm.SendShot(i, 140+float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "5 shots spooled", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 5
	})
	// Server still down: nothing delivered.
	mu.Lock()
	n := len(gotIDs)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("expected no deliveries while down, got %d", n)
	}

	mu.Lock()
	healthy = true
	mu.Unlock()

	want := len(readSpool(t, spoolDir)) // includes conn_open etc.
	eventually(t, "spool to drain", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotIDs) >= want
	})
	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, id := range gotIDs {
		if seen[id] {
			t.Fatalf("duplicate delivery of %s", id)
		}
		seen[id] = true
	}
}

// TestGSProRestart: when GSPro dies the LM connection is closed (forcing
// the connector's own reconnect), and a reconnect works.
func TestGSProRestart(t *testing.T) {
	gs, err := gsprotest.NewFakeGSPro(true)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()
	addr, spoolDir := startRelay(t, gs.Addr(), "")

	lm, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := lm.SendShot(1, 150); err != nil {
		t.Fatal(err)
	}
	eventually(t, "first shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 1
	})

	gs.DropConns()
	// The relay must close the LM side too; a write eventually fails.
	eventually(t, "LM connection to be closed", func() bool {
		return lm.SendRaw([]byte("{}")) != nil
	})

	lm2, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer lm2.Close()
	if err := lm2.SendShot(2, 149); err != nil {
		t.Fatal(err)
	}
	eventually(t, "second shot captured after reconnect", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 2
	})
	shots := spoolEvents(t, spoolDir, event.KindShot)
	if shots[0].ConnID == shots[1].ConnID {
		t.Fatal("expected distinct conn IDs across reconnect")
	}
}

// TestNewLMReplacesOld: a second LM connection displaces the first.
func TestNewLMReplacesOld(t *testing.T) {
	gs, err := gsprotest.NewFakeGSPro(true)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()
	addr, spoolDir := startRelay(t, gs.Addr(), "")

	lm1, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := lm1.SendShot(1, 150); err != nil {
		t.Fatal(err)
	}
	eventually(t, "first shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 1
	})

	lm2, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer lm2.Close()
	eventually(t, "old LM to be displaced", func() bool {
		return lm1.SendRaw([]byte("{}")) != nil
	})
	if err := lm2.SendShot(2, 151); err != nil {
		t.Fatal(err)
	}
	eventually(t, "shot from new LM captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 2
	})
}
