package relay

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/version"
)

// Status is the relay's shared observable state, rendered by the local
// status page so you can tell from the sim bay that everything is healthy.
type Status struct {
	mu sync.Mutex
	s  statusSnapshot

	pendingBytes func() int64
}

type statusSnapshot struct {
	Version           string    `json:"version"`
	StartedAt         time.Time `json:"started_at"`
	LMConnected       bool      `json:"lm_connected"`
	LMAddr            string    `json:"lm_addr,omitempty"`
	DeviceID          string    `json:"device_id,omitempty"`
	GSProConnected    bool      `json:"gspro_connected"`
	LastShotAt        time.Time `json:"last_shot_at"`
	LastHeartbeatAt   time.Time `json:"last_heartbeat_at"`
	LastPlayerClub    string    `json:"last_player_club,omitempty"`
	LastPlayerHanded  string    `json:"last_player_handed,omitempty"`
	ShotsCaptured     int64     `json:"shots_captured"`
	EventsCaptured    int64     `json:"events_captured"`
	TapDroppedBytes   int64     `json:"tap_dropped_bytes"`
	DecoderResyncs    int64     `json:"decoder_resyncs"`
	LogTailPath       string    `json:"log_tail_path,omitempty"`
	LogTailFileFound  bool      `json:"log_tail_file_found,omitempty"`
	LogBytesRead      int64     `json:"log_bytes_read,omitempty"`
	LogJSONFound      int64     `json:"log_json_found,omitempty"`
	LogShotsCaptured  int64     `json:"log_shots_captured,omitempty"`
	DupesDropped      int64     `json:"dupes_dropped,omitempty"`
	LastUploadAt      time.Time `json:"last_upload_at"`
	LastUploadError   string    `json:"last_upload_error,omitempty"`
	EventsUploaded    int64     `json:"events_uploaded"`
	SpoolPendingBytes int64     `json:"spool_pending_bytes"`
	ShippingEnabled   bool      `json:"shipping_enabled"`
}

func NewStatus(pendingBytes func() int64) *Status {
	return &Status{
		s:            statusSnapshot{Version: version.Version, StartedAt: time.Now()},
		pendingBytes: pendingBytes,
	}
}

func (st *Status) update(f func(*statusSnapshot)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f(&st.s)
}

func (st *Status) snapshot() statusSnapshot {
	st.mu.Lock()
	s := st.s
	st.mu.Unlock()
	if st.pendingBytes != nil {
		s.SpoolPendingBytes = st.pendingBytes()
	}
	return s
}

var statusTmpl = template.Must(template.New("status").Parse(`<!doctype html>
<meta http-equiv="refresh" content="2">
<title>simcap-relay</title>
<style>
 body{font-family:ui-monospace,monospace;background:#111;color:#ddd;padding:2rem;max-width:40rem;margin:auto}
 h1{font-size:1.2rem} table{border-collapse:collapse;width:100%}
 td{padding:.35rem .5rem;border-bottom:1px solid #333}
 .ok{color:#7c6} .bad{color:#e66} .dim{color:#888}
</style>
<h1>simcap-relay <span class="dim">{{.Version}}</span></h1>
<table>
<tr><td>LM connector (proxy)</td><td class="{{if .LMConnected}}ok{{else if .LogTailPath}}dim{{else}}bad{{end}}">{{if .LMConnected}}connected {{.LMAddr}} {{.DeviceID}}{{else}}not connected{{if .LogTailPath}} — normal for natively-connected LMs (Bushnell); those arrive via the log tail below{{end}}{{end}}</td></tr>
<tr><td>GSPro (proxy)</td><td class="{{if .GSProConnected}}ok{{else if .LogTailPath}}dim{{else}}bad{{end}}">{{if .GSProConnected}}connected{{else}}not connected{{end}}</td></tr>
<tr><td>Shots captured</td><td>{{.ShotsCaptured}}</td></tr>
<tr><td>Last shot</td><td>{{if .LastShotAt.IsZero}}<span class="dim">—</span>{{else}}{{.LastShotAt.Format "15:04:05"}}{{end}}</td></tr>
<tr><td>Last heartbeat</td><td>{{if .LastHeartbeatAt.IsZero}}<span class="dim">—</span>{{else}}{{.LastHeartbeatAt.Format "15:04:05"}}{{end}}</td></tr>
<tr><td>Current club</td><td>{{if .LastPlayerClub}}{{.LastPlayerClub}} ({{.LastPlayerHanded}}){{else}}<span class="dim">—</span>{{end}}</td></tr>
{{if .LogTailPath}}<tr><td>GSPro log tail</td><td class="{{if .LogTailFileFound}}ok{{else}}bad{{end}}">{{if .LogTailFileFound}}tailing{{else}}file not found{{end}} {{.LogTailPath}}</td></tr>
<tr><td class="dim">Log tail activity</td><td class="dim">{{.LogBytesRead}} B read · {{.LogJSONFound}} JSON objects · {{.LogShotsCaptured}} shots · {{.DupesDropped}} dupes dropped</td></tr>
{{end}}<tr><td>Spool pending</td><td class="{{if gt .SpoolPendingBytes 0}}bad{{else}}ok{{end}}">{{.SpoolPendingBytes}} bytes</td></tr>
<tr><td>Uploads</td><td>{{if not .ShippingEnabled}}<span class="dim">disabled (capture only)</span>{{else if .LastUploadError}}<span class="bad">{{.LastUploadError}}</span>{{else if .LastUploadAt.IsZero}}<span class="dim">none yet</span>{{else}}<span class="ok">{{.EventsUploaded}} events, last {{.LastUploadAt.Format "15:04:05"}}</span>{{end}}</td></tr>
<tr><td class="dim">Tap dropped / resyncs</td><td class="dim">{{.TapDroppedBytes}} B / {{.DecoderResyncs}}</td></tr>
</table>`))

// ServeStatus runs the local status page. It never fails the relay: errors
// are returned only for immediate listen failures.
func ServeStatus(addr string, st *Status) (*http.Server, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := statusTmpl.Execute(w, st.snapshot()); err != nil {
			fmt.Fprintf(w, "template error: %v", err)
		}
	})
	mux.HandleFunc("GET /statusz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st.snapshot())
	})
	srv := &http.Server{Addr: addr, Handler: mux}
	return srv, nil
}
