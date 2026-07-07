package rounds

import (
	"testing"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
)

func shot(at time.Time, club string) store.Shot {
	return store.Shot{EventID: club + at.Format("150405"), HitAt: at, Club: club, HasBall: true}
}

func pt(at time.Time) store.PlayerInfo {
	return store.PlayerInfo{At: at, Club: "PT"}
}

func TestSuggestSplitsOnPuttThenTee(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	shots := []store.Shot{
		shot(t0, "DR"),
		shot(t0.Add(45*time.Second), "7I"),
		// putt 201 at +90s, then driver at +3m → new hole
		shot(t0.Add(3*time.Minute), "DR"),
		shot(t0.Add(4*time.Minute), "9I"),
	}
	infos := []store.PlayerInfo{pt(t0.Add(90 * time.Second))}
	segs := Suggest(shots, infos)
	if len(segs) != 2 || len(segs[0]) != 2 || len(segs[1]) != 2 {
		t.Fatalf("want [2 2], got %d segments: %v", len(segs), lens(segs))
	}
}

func TestSuggestSplitsOnHardGap(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	shots := []store.Shot{
		shot(t0, "7I"),
		shot(t0.Add(7*time.Minute), "7I"), // long gap, no PT info at all
	}
	segs := Suggest(shots, nil)
	if len(segs) != 2 {
		t.Fatalf("want 2 segments, got %d", len(segs))
	}
}

func TestSuggestKeepsMidHoleShotsTogether(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	// Par 5: DR, 3W, SW — no putt events between, moderate gaps.
	shots := []store.Shot{
		shot(t0, "DR"),
		shot(t0.Add(70*time.Second), "3W"),
		shot(t0.Add(150*time.Second), "SW"),
	}
	segs := Suggest(shots, nil)
	if len(segs) != 1 || len(segs[0]) != 3 {
		t.Fatalf("want one 3-shot segment, got %v", lens(segs))
	}
	if GuessPar(segs[0]) != 5 {
		t.Fatalf("par guess = %d, want 5", GuessPar(segs[0]))
	}
}

func TestSuggestDropsExcluded(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	s1 := shot(t0, "DR")
	s2 := shot(t0.Add(30*time.Second), "DR")
	s2.Excluded = true
	segs := Suggest([]store.Shot{s1, s2}, nil)
	if len(segs) != 1 || len(segs[0]) != 1 {
		t.Fatalf("excluded shot leaked into segmentation: %v", lens(segs))
	}
}

func TestSuggestSoftGapNeedsPutt(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	shots := []store.Shot{
		shot(t0, "7I"),
		shot(t0.Add(3*time.Minute), "8I"), // 3m gap: same hole without a putt signal
	}
	if segs := Suggest(shots, nil); len(segs) != 1 {
		t.Fatalf("split without putt signal: %v", lens(segs))
	}
	infos := []store.PlayerInfo{pt(t0.Add(time.Minute))}
	if segs := Suggest(shots, infos); len(segs) != 2 {
		t.Fatalf("no split despite putt + soft gap: %v", lens(Suggest(shots, infos)))
	}
}

func TestGuessPar3(t *testing.T) {
	t0 := time.Date(2026, 7, 1, 18, 0, 0, 0, time.UTC)
	if p := GuessPar([]store.Shot{shot(t0, "7I")}); p != 3 {
		t.Fatalf("par = %d, want 3", p)
	}
}

func lens(segs [][]store.Shot) []int {
	out := make([]int, len(segs))
	for i, s := range segs {
		out[i] = len(s)
	}
	return out
}
