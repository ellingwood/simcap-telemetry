package relay

import (
	"testing"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

func TestDeduperSuppressesInsideWindow(t *testing.T) {
	d := newDeduper()
	now := time.Now()
	ball := &gspro.BallData{Speed: 150.1, HLA: -1.2, VLA: 12.4, TotalSpin: 2600}

	if d.isDuplicate(shotKey(ball), now) {
		t.Fatal("first sighting flagged as duplicate")
	}
	if !d.isDuplicate(shotKey(ball), now.Add(3*time.Second)) {
		t.Fatal("second sighting inside window not suppressed")
	}
	if d.isDuplicate(shotKey(ball), now.Add(3*time.Second+dedupeWindow)) {
		t.Fatal("sighting after window suppressed")
	}
}

func TestDeduperDistinctShotsPass(t *testing.T) {
	d := newDeduper()
	now := time.Now()
	a := &gspro.BallData{Speed: 150.1, HLA: -1.2, VLA: 12.4, TotalSpin: 2600}
	b := &gspro.BallData{Speed: 150.2, HLA: -1.2, VLA: 12.4, TotalSpin: 2600}
	d.isDuplicate(shotKey(a), now)
	if d.isDuplicate(shotKey(b), now) {
		t.Fatal("distinct ball data suppressed")
	}
}

func TestDeduperNilAndEmpty(t *testing.T) {
	var d *deduper // single capture source: dedupe disabled
	if d.isDuplicate("shot|1|2|3|4", time.Now()) {
		t.Fatal("nil deduper suppressed an event")
	}
	live := newDeduper()
	for range 2 { // repeated empty keys must never suppress each other
		if live.isDuplicate(shotKey(nil), time.Now()) {
			t.Fatal("empty key treated as duplicate")
		}
	}
}

func TestDeduperPlayerInfo(t *testing.T) {
	d := newDeduper()
	now := time.Now()
	if d.isDuplicate(playerInfoKey("RH", "PT"), now) {
		t.Fatal("first 201 flagged")
	}
	if !d.isDuplicate(playerInfoKey("RH", "PT"), now.Add(time.Second)) {
		t.Fatal("duplicate 201 not suppressed")
	}
	if d.isDuplicate(playerInfoKey("RH", "DR"), now.Add(2*time.Second)) {
		t.Fatal("club change suppressed")
	}
}
