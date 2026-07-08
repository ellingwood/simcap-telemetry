package relay

import (
	"fmt"
	"sync"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// dedupeWindow is how long a captured event's fingerprint suppresses an
// identical one. It only needs to cover the skew between capture sources
// (a shot crossing the proxy vs the same shot flushed to the GSPro log);
// two genuinely distinct shots never land inside it with identical
// measurements at 0.1 precision.
const dedupeWindow = 15 * time.Second

// deduper suppresses the same physical event arriving via two capture
// sources at once — e.g. an Open Connect LM whose shots cross the proxy
// AND appear in the GSPro Connect log the relay is tailing.
type deduper struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newDeduper() *deduper {
	return &deduper{seen: make(map[string]time.Time)}
}

// shotKey fingerprints a shot by its measured ball flight. Ball data is
// the one block every source carries; club data and shot numbers differ
// per source.
func shotKey(b *gspro.BallData) string {
	if b == nil {
		return ""
	}
	return fmt.Sprintf("shot|%.1f|%.1f|%.1f|%.0f",
		float64(b.Speed), float64(b.HLA), float64(b.VLA), float64(b.TotalSpin))
}

// playerInfoKey fingerprints a Code-201 player-info event.
func playerInfoKey(handed, club string) string {
	return "pi|" + handed + "|" + club
}

// isDuplicate reports whether key was already seen inside the window and
// records it either way. Empty keys are never duplicates. A nil deduper
// (single capture source configured) never suppresses anything.
func (d *deduper) isDuplicate(key string, now time.Time) bool {
	if d == nil || key == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	at, dup := d.seen[key]
	dup = dup && now.Sub(at) < dedupeWindow
	d.seen[key] = now
	if len(d.seen) > 256 {
		for k, t := range d.seen {
			if now.Sub(t) >= dedupeWindow {
				delete(d.seen, k)
			}
		}
	}
	return dup
}
