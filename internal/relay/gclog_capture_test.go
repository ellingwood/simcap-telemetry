package relay

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro/gsprotest"
)

// startRelayWithLog is startRelay plus a GSPro log file for the tailer.
func startRelayWithLog(t *testing.T, gsproAddr, logPath string) (addr, spoolDir string) {
	t.Helper()
	spoolDir = t.TempDir()
	cfg := DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.GSProAddr = gsproAddr
	cfg.SpoolDir = spoolDir
	cfg.StatusAddr = ""
	cfg.GSProLog = logPath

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

func appendLog(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// TestLogCapture proves the Bushnell/native-connection path: shots that
// never cross the proxy are captured from the GSPro log with the right
// provenance, and putter 201s in the log land in the player-info timeline.
func TestLogCapture(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "gspro.log")
	appendLog(t, logPath, "2026-07-07 09:00:00.000 [INFO] GSProConnect starting\n")
	_, spoolDir := startRelayWithLog(t, "127.0.0.1:1", logPath) // GSPro addr unused: no LM connects

	// Wait for the tailer to notice the file so appends aren't mistaken
	// for pre-existing history.
	time.Sleep(1200 * time.Millisecond)

	shot := gspro.LMMessage{
		DeviceID:   "Bushnell Launch Pro",
		Units:      "Yards",
		ShotNumber: 7,
		BallData:   &gspro.BallData{Speed: 148.3, HLA: -2.1, VLA: 13.0, TotalSpin: 2450, CarryDistance: 231},
		// Deliberately no ShotDataOptions: native log entries may not be
		// verbatim Open Connect messages; BallData alone must suffice.
	}
	b, _ := json.Marshal(shot)
	appendLog(t, logPath, "2026-07-07 09:01:00.000 [INFO] Ball data received: "+string(b)+"\n")
	appendLog(t, logPath, `09:01:30 [INFO] player update {"Code":201,"Message":"GSPro Player Information","Player":{"Handed":"RH","Club":"PT"}}`+"\n")

	eventually(t, "log shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 1
	})
	eventually(t, "log 201 captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindPlayerInfo)) == 1
	})

	shots := spoolEvents(t, spoolDir, event.KindShot)
	if shots[0].Source != event.SourceGSProLog {
		t.Fatalf("shot source = %q, want %q", shots[0].Source, event.SourceGSProLog)
	}
	if shots[0].DeviceID != "Bushnell Launch Pro" {
		t.Fatalf("device = %q", shots[0].DeviceID)
	}
	var d event.ShotData
	if err := json.Unmarshal(shots[0].Data, &d); err != nil || d.Ball == nil {
		t.Fatalf("shot data: %v %+v", err, d)
	}
	if float64(d.Ball.Speed) != 148.3 || d.ShotNumber != 7 {
		t.Fatalf("ball data mangled: %+v", d)
	}
}

// TestLogCaptureForesight proves the real-world Bushnell format works
// end-to-end: GSPro Connect's ForesightForm ball-data lines (verbatim
// from a photographed ConnectDebug.txt) become shot events.
func TestLogCaptureForesight(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "ConnectDebug.txt")
	appendLog(t, logPath, "2026-07-09 12:00:00,000 [1] INFO VGPconnect.ForesightForm [(null)] - boot\r\n")
	_, spoolDir := startRelayWithLog(t, "127.0.0.1:1", logPath)
	time.Sleep(1200 * time.Millisecond) // tailer must latch onto the file first

	appendLog(t, logPath,
		"2026-07-09 15:19:52,480 [1] INFO VGPconnect.ForesightForm [(null)] - Sending Shot\r\n"+
			"2026-07-09 15:19:52,481 [1] INFO VGPconnect.ForesightForm [(null)] - Logging ball data IMMEDIATELY before sending to GSPro\r\n"+
			"2026-07-09 15:19:52,481 [1] INFO VGPconnect.ForesightForm [(null)] - [85.03722,7.877916,-0.9883529,1002.0,3649.258,3509.0,15.9367695,0.0]\r\n")

	eventually(t, "foresight shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 1
	})
	shots := spoolEvents(t, spoolDir, event.KindShot)
	if shots[0].Source != event.SourceGSProLog {
		t.Fatalf("source = %q", shots[0].Source)
	}
	var d event.ShotData
	if err := json.Unmarshal(shots[0].Data, &d); err != nil || d.Ball == nil {
		t.Fatalf("shot data: %v %+v", err, d)
	}
	if float64(d.Ball.Speed) != 85.03722 || float64(d.Ball.VLA) != 7.877916 ||
		float64(d.Ball.HLA) != -0.9883529 || float64(d.Ball.TotalSpin) != 3649.258 {
		t.Fatalf("ball data mangled: %+v", d.Ball)
	}
	// The envelope must round-trip the log line verbatim (as a JSON string).
	var rawLine string
	if err := json.Unmarshal(shots[0].Raw, &rawLine); err != nil || !strings.Contains(rawLine, "[85.03722,") {
		t.Fatalf("raw log line not preserved: %v %q", err, rawLine)
	}
}

// TestLogProxyDedupe proves running both capture sources at once is safe:
// a shot that crosses the proxy AND shows up in the GSPro log is stored
// exactly once.
func TestLogProxyDedupe(t *testing.T) {
	gs, err := gsprotest.NewFakeGSPro(true)
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()

	logPath := filepath.Join(t.TempDir(), "gspro.log")
	appendLog(t, logPath, "boot\n")
	addr, spoolDir := startRelayWithLog(t, gs.Addr(), logPath)
	time.Sleep(1200 * time.Millisecond) // tailer must see the file first

	lm, err := gsprotest.DialLM(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()

	shot := gspro.LMMessage{
		DeviceID:        "uneekor",
		Units:           "Yards",
		ShotNumber:      1,
		BallData:        &gspro.BallData{Speed: 152.6, HLA: 1.4, VLA: 11.8, TotalSpin: 2700, CarryDistance: 244},
		ShotDataOptions: gspro.ShotDataOptions{ContainsBallData: true},
	}
	wire, _ := json.Marshal(shot)
	if err := lm.SendRaw(wire); err != nil {
		t.Fatal(err)
	}
	eventually(t, "proxy shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 1
	})

	// GSPro Connect logs the same traffic the proxy just forwarded.
	b, _ := json.Marshal(shot)
	appendLog(t, logPath, "10:00:00 [INFO] LM message: "+string(b)+"\n")

	// A different shot after it proves the tailer processed the log line
	// (so the dedupe, not slowness, explains the count staying at 1+1).
	shot2 := shot
	shot2.ShotNumber = 2
	shot2.BallData = &gspro.BallData{Speed: 101.9, HLA: 0.3, VLA: 18.5, TotalSpin: 6400, CarryDistance: 155}
	b2, _ := json.Marshal(shot2)
	appendLog(t, logPath, "10:00:05 [INFO] LM message: "+string(b2)+"\n")

	eventually(t, "second (distinct) log shot captured", func() bool {
		return len(spoolEvents(t, spoolDir, event.KindShot)) == 2
	})
	time.Sleep(1200 * time.Millisecond) // window for a wrongly-undeduped third row
	shots := spoolEvents(t, spoolDir, event.KindShot)
	if len(shots) != 2 {
		t.Fatalf("expected 2 unique shots, got %d", len(shots))
	}
	if shots[0].Source != event.SourceProxy || shots[1].Source != event.SourceGSProLog {
		t.Fatalf("sources = %q, %q", shots[0].Source, shots[1].Source)
	}
}
