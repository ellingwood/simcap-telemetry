// Package rounds turns a session's shot stream into a suggested hole
// segmentation. Open Connect carries no hole numbers, so this is
// heuristic by design: suggestions are pre-filled for the user to adjust
// and confirm, never auto-committed.
package rounds

import (
	"strings"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
)

const (
	// hardGap alone starts a new hole (walking to the next tee plus
	// GSPro's transition takes a while; mid-hole shots come faster).
	hardGap = 6 * time.Minute
	// softGap starts a new hole only when putting (a PT club change)
	// was seen since the previous shot.
	softGap = 2 * time.Minute
)

func isTeeClub(club string) bool {
	c := strings.ToUpper(club)
	if c == "DR" {
		return true
	}
	return len(c) == 2 && (c[1] == 'W' || c[1] == 'H')
}

func isPutter(club string) bool { return strings.EqualFold(club, "PT") }

// Suggest segments a session's non-excluded shots into holes using three
// signals, strongest first:
//  1. a putter 201 followed by a tee club on the next shot,
//  2. a long idle gap (hardGap),
//  3. a putter 201 plus a moderate gap (softGap).
//
// Excluded shots are dropped entirely.
func Suggest(shots []store.Shot, infos []store.PlayerInfo) [][]store.Shot {
	var included []store.Shot
	for _, s := range shots {
		if !s.Excluded {
			included = append(included, s)
		}
	}
	if len(included) == 0 {
		return nil
	}

	// puttedBetween reports whether a PT 201 occurred in (a, b].
	puttedBetween := func(a, b time.Time) bool {
		for _, pi := range infos {
			if isPutter(pi.Club) && pi.At.After(a) && !pi.At.After(b) {
				return true
			}
		}
		return false
	}

	segments := [][]store.Shot{{included[0]}}
	for i := 1; i < len(included); i++ {
		prev, cur := included[i-1], included[i]
		gap := cur.HitAt.Sub(prev.HitAt)
		putted := puttedBetween(prev.HitAt, cur.HitAt)

		newHole := gap >= hardGap ||
			(putted && isTeeClub(cur.Club)) ||
			(putted && gap >= softGap)
		if newHole {
			segments = append(segments, nil)
		}
		last := len(segments) - 1
		segments[last] = append(segments[last], cur)
	}
	return segments
}

// GuessPar estimates par from the launch-monitor stroke count (putts are
// invisible): 1 full shot → par 3, 2 → par 4, 3+ → par 5.
func GuessPar(segment []store.Shot) int {
	full := 0
	for _, s := range segment {
		if !isPutter(s.Club) {
			full++
		}
	}
	switch {
	case full <= 1:
		return 3
	case full == 2:
		return 4
	default:
		return 5
	}
}

// EventIDs projects a segmentation to hole → event-ID lists.
func EventIDs(segments [][]store.Shot) [][]string {
	out := make([][]string, len(segments))
	for i, seg := range segments {
		for _, s := range seg {
			out[i] = append(out[i], s.EventID)
		}
	}
	return out
}

// ParGuesses returns GuessPar for every segment.
func ParGuesses(segments [][]store.Shot) []int {
	out := make([]int, len(segments))
	for i, seg := range segments {
		out[i] = GuessPar(seg)
	}
	return out
}
