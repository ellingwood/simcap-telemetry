package store

import (
	"context"
	"testing"
	"time"
)

// seedSessionShots ingests a 6-shot session and returns (sessionID, eventIDs).
func seedSessionShots(t *testing.T, s *Store) (string, []string) {
	t.Helper()
	base := time.Now().Add(-2 * time.Hour)
	clubs := []string{"DR", "7I", "DR", "9I", "5I", "SW"}
	var ids []string
	for i, club := range clubs {
		e := shotEnv(t, base.Add(time.Duration(i)*time.Minute), i+1, club, 150)
		ids = append(ids, e.ID)
		ingest(t, s, e)
	}
	var sessionID string
	if err := s.db.QueryRow(`SELECT id FROM sessions LIMIT 1`).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	return sessionID, ids
}

func TestRoundLifecycle(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	sessionID, ids := seedSessionShots(t, s)

	// Two suggested holes: [0,1] and [2,3,4,5].
	roundID, err := s.CreateRound(ctx, sessionID, time.Now(), [][]string{ids[:2], ids[2:]}, []int{4, 5})
	if err != nil {
		t.Fatal(err)
	}

	holes, err := s.RoundHoles(ctx, roundID)
	if err != nil {
		t.Fatal(err)
	}
	if len(holes) != 2 || holes[0].Par != 4 || holes[1].Par != 5 || len(holes[1].Shots) != 4 {
		t.Fatalf("bad initial holes: %+v", holes)
	}

	// Split hole 2 at its third shot (ids[4]) → 3 holes.
	if err := s.SplitHole(ctx, roundID, ids[4]); err != nil {
		t.Fatal(err)
	}
	holes, _ = s.RoundHoles(ctx, roundID)
	if len(holes) != 3 || len(holes[1].Shots) != 2 || len(holes[2].Shots) != 2 {
		t.Fatalf("bad holes after split: %d holes", len(holes))
	}
	// Hole 1 meta preserved by position.
	if holes[0].Par != 4 {
		t.Fatalf("par lost on split: %+v", holes[0])
	}

	// Merge hole 3 back into hole 2.
	if err := s.MergeHole(ctx, roundID, 3); err != nil {
		t.Fatal(err)
	}
	holes, _ = s.RoundHoles(ctx, roundID)
	if len(holes) != 2 || len(holes[1].Shots) != 4 {
		t.Fatalf("bad holes after merge: %d holes, %d shots in hole 2", len(holes), len(holes[1].Shots))
	}

	// Mulligan flag survives resegmentation.
	if err := s.SetMulligan(ctx, roundID, ids[3], true); err != nil {
		t.Fatal(err)
	}
	if err := s.SplitHole(ctx, roundID, ids[4]); err != nil {
		t.Fatal(err)
	}
	if err := s.MergeHole(ctx, roundID, 3); err != nil {
		t.Fatal(err)
	}
	holes, _ = s.RoundHoles(ctx, roundID)
	foundMul := false
	for _, sh := range holes[1].Shots {
		if sh.EventID == ids[3] && sh.IsMulligan {
			foundMul = true
		}
	}
	if !foundMul {
		t.Fatal("mulligan flag lost across split/merge")
	}
	if holes[1].StrokesFromShots() != 3 {
		t.Fatalf("mulligan counted as stroke: %d", holes[1].StrokesFromShots())
	}

	// Confirm requires scores on every hole.
	if err := s.ConfirmRound(ctx, roundID); err == nil {
		t.Fatal("confirm succeeded without scores")
	}
	if err := s.UpdateHole(ctx, roundID, 1, 4, 5, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateHole(ctx, roundID, 2, 5, 6, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmRound(ctx, roundID); err != nil {
		t.Fatal(err)
	}
	r, _ := s.GetRound(ctx, roundID)
	if r.Status != "confirmed" || r.GrossScore != 11 {
		t.Fatalf("confirmed round: %+v", r)
	}

	// Metadata round-trips (the future simhandicap-v2 export payload).
	meta := RoundMeta{
		CourseID: "pebble", CourseName: "Pebble Beach", TeeName: "White",
		CourseRating: 72.8, Slope: 128,
		PuttingMode: "gimme_5", PinPlacement: "fri", Wind: "off", Mulligans: "off",
	}
	if err := s.UpdateRoundMeta(ctx, roundID, meta); err != nil {
		t.Fatal(err)
	}
	r, _ = s.GetRound(ctx, roundID)
	if r.CourseID != "pebble" || r.Slope != 128 || r.PuttingMode != "gimme_5" {
		t.Fatalf("meta lost: %+v", r)
	}
}

func TestDeleteRoundCascades(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	sessionID, ids := seedSessionShots(t, s)
	roundID, err := s.CreateRound(ctx, sessionID, time.Now(), [][]string{ids}, []int{5})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRound(ctx, roundID); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM round_shot_assignments WHERE round_id = ?`, roundID).Scan(&n)
	if n != 0 {
		t.Fatalf("assignments not cascaded: %d", n)
	}
	// Shots themselves must survive.
	s.db.QueryRow(`SELECT COUNT(*) FROM shots`).Scan(&n)
	if n != len(ids) {
		t.Fatalf("shots deleted with round: %d", n)
	}
}
