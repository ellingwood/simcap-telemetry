package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"), 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var seqCounter uint64

func shotEnv(t *testing.T, at time.Time, shotNumber int, club string, carry float64) event.Envelope {
	t.Helper()
	seqCounter++
	data, err := json.Marshal(event.ShotData{
		ShotNumber: shotNumber,
		Units:      "Yards",
		Ball:       &gspro.BallData{Speed: 145, HLA: 1.2, VLA: 12, TotalSpin: 2500, CarryDistance: gspro.Flex(carry)},
		Club:       &gspro.ClubData{Speed: 100, Path: 1},
		GSProClub:  club,
		Handed:     "RH",
	})
	if err != nil {
		t.Fatal(err)
	}
	return event.Envelope{
		ID: ulid.Make().String(), V: 1, Kind: event.KindShot,
		ClientTS: at, Seq: seqCounter, DeviceID: "test", ConnID: "c1",
		Data: data, Raw: json.RawMessage(`{"DeviceID":"test"}`),
	}
}

func playerEnv(t *testing.T, at time.Time, club string) event.Envelope {
	t.Helper()
	seqCounter++
	data, _ := json.Marshal(event.PlayerInfoData{Handed: "RH", Club: club})
	return event.Envelope{
		ID: ulid.Make().String(), V: 1, Kind: event.KindPlayerInfo,
		ClientTS: at, Seq: seqCounter, ConnID: "c1", Data: data,
	}
}

func ingest(t *testing.T, s *Store, envs ...event.Envelope) (int, int) {
	t.Helper()
	acc, dup, err := s.IngestBatch(context.Background(), event.Batch{
		BatchID: ulid.Make().String(), SentAt: time.Now(), Events: envs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return acc, dup
}

func TestIngestAndDedupe(t *testing.T) {
	s := openTest(t)
	base := time.Now().Add(-time.Hour)
	envs := []event.Envelope{
		playerEnv(t, base, "DR"),
		shotEnv(t, base.Add(10*time.Second), 1, "DR", 245),
		shotEnv(t, base.Add(50*time.Second), 2, "7I", 155),
	}
	acc, dup := ingest(t, s, envs...)
	if acc != 3 || dup != 0 {
		t.Fatalf("first ingest: acc=%d dup=%d", acc, dup)
	}
	// Replay the identical batch: everything must dedupe, no double rows.
	acc, dup = ingest(t, s, envs...)
	if acc != 0 || dup != 3 {
		t.Fatalf("replay: acc=%d dup=%d", acc, dup)
	}
	var shots, sessions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM shots`).Scan(&shots); err != nil {
		t.Fatal(err)
	}
	s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if shots != 2 || sessions != 1 {
		t.Fatalf("want 2 shots in 1 session, got %d in %d", shots, sessions)
	}
	var club string
	s.db.QueryRow(`SELECT club_norm FROM shots WHERE shot_number = 2`).Scan(&club)
	if club != "7I" {
		t.Fatalf("club_norm = %q, want 7I", club)
	}
}

func TestSessionGapOpensNewSession(t *testing.T) {
	s := openTest(t)
	base := time.Now().Add(-4 * time.Hour)
	ingest(t, s,
		shotEnv(t, base, 1, "DR", 240),
		shotEnv(t, base.Add(time.Minute), 2, "7I", 150),
		// 90 minutes of idle: next shot is a new session.
		shotEnv(t, base.Add(91*time.Minute), 3, "DR", 238),
	)
	var sessions int
	s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if sessions != 2 {
		t.Fatalf("want 2 sessions, got %d", sessions)
	}
	var counts []int
	rows, _ := s.db.Query(`SELECT shot_count FROM sessions ORDER BY started_at`)
	for rows.Next() {
		var c int
		rows.Scan(&c)
		counts = append(counts, c)
	}
	rows.Close()
	if len(counts) != 2 || counts[0] != 2 || counts[1] != 1 {
		t.Fatalf("shot counts = %v", counts)
	}
}

func TestPlayerContextFallback(t *testing.T) {
	s := openTest(t)
	base := time.Now().Add(-time.Hour)
	// 201 arrives, then a shot whose relay-side context was lost
	// (GSProClub empty) — the server backfills from the 201 timeline.
	shot := shotEnv(t, base.Add(5*time.Second), 1, "", 160)
	ingest(t, s, playerEnv(t, base, "5I"), shot)
	var club string
	if err := s.db.QueryRow(`SELECT gspro_club FROM shots WHERE event_id = ?`, shot.ID).Scan(&club); err != nil {
		t.Fatal(err)
	}
	if club != "5I" {
		t.Fatalf("fallback club = %q, want 5I", club)
	}
}

func TestPlayerInfoDoesNotOpenSession(t *testing.T) {
	s := openTest(t)
	ingest(t, s, playerEnv(t, time.Now(), "DR"))
	var sessions int
	s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Fatalf("player_info alone opened a session")
	}
}

func TestCloseIdleSessions(t *testing.T) {
	s := openTest(t)
	ingest(t, s, shotEnv(t, time.Now().Add(-2*time.Hour), 1, "DR", 240))
	if err := s.CloseIdleSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE ended_at IS NULL`).Scan(&open)
	if open != 0 {
		t.Fatalf("expected idle session closed, %d still open", open)
	}
}

func TestStats(t *testing.T) {
	s := openTest(t)
	ingest(t, s, shotEnv(t, time.Now(), 1, "DR", 240))
	st, err := s.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Events != 1 || st.Shots != 1 || st.Sessions != 1 {
		t.Fatalf("stats = %+v", st)
	}
}
