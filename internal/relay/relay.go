// Package relay implements the simcap-telemetry client: a transparent TCP
// proxy between a launch-monitor connector and GSPro Connect that captures
// shot telemetry to a disk spool and ships it to the telemetry server.
//
// Prime directive: gameplay must never break because of us. The byte path
// is plain io.Copy; parsing, spooling, and shipping all happen out of band
// and their failures are observable but never fatal to the proxy.
package relay

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
	"github.com/austinellingwood/simcap-telemetry/internal/relay/gclog"
	"github.com/austinellingwood/simcap-telemetry/internal/relay/spool"
)

const heartbeatGapAfter = 30 * time.Second

type Relay struct {
	cfg    Config
	log    *slog.Logger
	spool  *spool.Spool
	status *Status

	// dedupe is non-nil only when two capture sources run at once (proxy +
	// GSPro log tail), the one case where the same shot can arrive twice.
	dedupe *deduper

	// logUnmatched counts log JSON objects that matched no known shape,
	// so only the first few get logged verbatim.
	logUnmatched atomic.Int64

	seqMu sync.Mutex
	seq   uint64

	sessMu sync.Mutex
	sess   *session

	readyOnce sync.Once
	ready     chan struct{}
	boundAddr net.Addr

	hbMu          sync.Mutex
	lastHeartbeat time.Time
	gapFlagged    bool
}

func New(cfg Config, log *slog.Logger) (*Relay, error) {
	sp, err := spool.Open(cfg.SpoolDir)
	if err != nil {
		return nil, err
	}
	r := &Relay{cfg: cfg, log: log, spool: sp, ready: make(chan struct{})}
	if cfg.GSProLog != "" {
		r.dedupe = newDeduper()
	}
	r.status = NewStatus(sp.PendingBytes)
	r.status.update(func(st *statusSnapshot) {
		st.ShippingEnabled = cfg.ServerURL != ""
		st.LogTailPath = cfg.GSProLog
	})
	return r, nil
}

// Status exposes the relay's observable state (for the status page).
func (r *Relay) Status() *Status { return r.status }

// BoundAddr blocks until Run has bound its listener, then returns the
// actual listen address (useful with ":0" in tests).
func (r *Relay) BoundAddr() net.Addr {
	<-r.ready
	return r.boundAddr
}

// Run serves until ctx is cancelled.
func (r *Relay) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", r.cfg.ListenAddr)
	if err != nil {
		return err
	}
	defer ln.Close()
	r.boundAddr = ln.Addr()
	r.readyOnce.Do(func() { close(r.ready) })
	r.log.Info("relay listening", "listen", ln.Addr().String(), "gspro", r.cfg.GSProAddr)

	var statusSrv *http.Server
	if r.cfg.StatusAddr != "" {
		statusSrv, err = ServeStatus(r.cfg.StatusAddr, r.status)
		if err == nil {
			go func() {
				if serr := statusSrv.ListenAndServe(); serr != nil && serr != http.ErrServerClosed {
					r.log.Warn("status page failed", "err", serr)
				}
			}()
		}
	}

	if r.cfg.ServerURL != "" {
		sh := NewShipper(r.cfg.ServerURL, r.cfg.APIKey, r.spool, r.status, r.log)
		go sh.Run(ctx)
	} else {
		r.log.Warn("no server_url configured: capture-only mode, events stay in the spool")
	}
	go r.heartbeatMonitor(ctx)

	if r.cfg.GSProLog != "" {
		tailer := gclog.NewTailer(r.cfg.GSProLog, r.handleLogEvent, r.log)
		go tailer.Run(ctx)
		go r.watchLogTail(ctx, tailer)
		r.log.Info("gspro log capture enabled", "path", r.cfg.GSProLog)
	}

	go func() {
		<-ctx.Done()
		ln.Close()
		if statusSrv != nil {
			sctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = statusSrv.Shutdown(sctx)
		}
		r.closeCurrentSession()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.log.Warn("accept failed", "err", err)
			continue
		}
		go r.handleLM(conn)
	}
}

// handleLM starts a session for a new launch-monitor connection. A new
// connection replaces any existing one (connectors reconnect; newest wins).
func (r *Relay) handleLM(lm net.Conn) {
	log := r.log.With("lm", lm.RemoteAddr().String())
	gs, err := net.DialTimeout("tcp", r.cfg.GSProAddr, 5*time.Second)
	if err != nil {
		// Refusing the LM by closing forces its own retry loop, the
		// same behavior it would see if GSPro weren't running.
		log.Warn("cannot reach GSPro, dropping LM connection", "gspro", r.cfg.GSProAddr, "err", err)
		lm.Close()
		return
	}

	s := &session{relay: r, connID: event.NewID(), lm: lm, gspro: gs, log: log}
	r.sessMu.Lock()
	if r.sess != nil {
		r.sess.lm.Close()
		r.sess.gspro.Close()
	}
	r.sess = s
	r.sessMu.Unlock()

	r.status.update(func(st *statusSnapshot) {
		st.LMConnected = true
		st.LMAddr = lm.RemoteAddr().String()
		st.GSProConnected = true
	})
	log.Info("session started", "conn_id", s.connID)
	s.run()
	log.Info("session ended", "conn_id", s.connID)

	r.sessMu.Lock()
	if r.sess == s {
		r.sess = nil
		r.status.update(func(st *statusSnapshot) {
			st.LMConnected = false
			st.GSProConnected = false
		})
	}
	r.sessMu.Unlock()
}

func (r *Relay) closeCurrentSession() {
	r.sessMu.Lock()
	defer r.sessMu.Unlock()
	if r.sess != nil {
		r.sess.lm.Close()
		r.sess.gspro.Close()
	}
}

func (r *Relay) nextSeq() uint64 {
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	r.seq++
	return r.seq
}

// emit spools an event observed outside any device context.
func (r *Relay) emit(kind event.Kind, connID string, data any, raw json.RawMessage) {
	r.emitSourced(event.SourceProxy, kind, "", connID, data, raw)
}

// emitSourced spools an event. Spool failures are logged, never propagated —
// capture is best-effort by design, gameplay is not.
func (r *Relay) emitSourced(source string, kind event.Kind, deviceID, connID string, data any, raw json.RawMessage) {
	env, err := event.New(kind, r.nextSeq(), deviceID, connID, data, raw)
	if err != nil {
		r.log.Error("marshal event", "kind", kind, "err", err)
		return
	}
	env.Source = source
	if err := r.spool.Append(env); err != nil {
		r.log.Error("spool append failed", "kind", kind, "err", err)
		return
	}
	r.status.update(func(st *statusSnapshot) { st.EventsCaptured++ })
}

// emitShot spools a shot after cross-source dedupe and updates the shared
// shot counters. Both capture sources funnel through here.
func (r *Relay) emitShot(source, deviceID, connID string, data event.ShotData, raw json.RawMessage) {
	var speed, carry float64
	if data.Ball != nil {
		speed, carry = float64(data.Ball.Speed), float64(data.Ball.CarryDistance)
	}
	if r.dedupe.isDuplicate(shotKey(data.Ball), time.Now()) {
		r.log.Info("duplicate shot dropped", "source", source, "ball_speed", speed)
		r.status.update(func(st *statusSnapshot) { st.DupesDropped++ })
		return
	}
	r.emitSourced(source, event.KindShot, deviceID, connID, data, raw)
	r.log.Info("shot captured", "source", source, "device", deviceID,
		"shot_number", data.ShotNumber, "ball_speed", speed, "carry", carry)
	r.status.update(func(st *statusSnapshot) {
		st.ShotsCaptured++
		st.LastShotAt = time.Now()
		if source == event.SourceGSProLog {
			st.LogShotsCaptured++
		}
	})
}

// emitPlayerInfo spools a Code-201 player-info event after dedupe.
func (r *Relay) emitPlayerInfo(source, deviceID, connID string, data event.PlayerInfoData, raw json.RawMessage) {
	if r.dedupe.isDuplicate(playerInfoKey(data.Handed, data.Club), time.Now()) {
		r.status.update(func(st *statusSnapshot) { st.DupesDropped++ })
		return
	}
	r.emitSourced(source, event.KindPlayerInfo, deviceID, connID, data, raw)
	r.log.Info("player info captured", "source", source, "club", data.Club, "handed", data.Handed)
	r.status.update(func(st *statusSnapshot) {
		st.LastPlayerClub = data.Club
		st.LastPlayerHanded = data.Handed
	})
}

// unmatchedLogMax bounds how many unrecognized log JSON objects get
// logged verbatim — enough to diagnose an unknown log format without
// flooding when the log is full of unrelated JSON.
const unmatchedLogMax = 5

// handleLogEvent classifies what the log tailer found: a Foresight
// ball-data line (the Bushnell Launch Pro path) or an embedded JSON
// object. JSON shots are recognized leniently — BallData present is
// enough, whether or not the logged shape carries Open Connect's
// ShotDataOptions.
func (r *Relay) handleLogEvent(ev gclog.Event) {
	r.status.update(func(st *statusSnapshot) { st.LogJSONFound++ })
	if ev.Ball != nil {
		// The source log line isn't JSON; wrap it as a JSON string so it
		// still travels verbatim in the envelope's raw slot.
		rawLine, _ := json.Marshal(string(ev.Raw))
		r.emitShot(event.SourceGSProLog, "gspro-log", "",
			event.ShotData{Ball: ev.Ball}, rawLine)
		return
	}
	raw := ev.JSON
	if msg, err := gspro.ParseLMMessage(raw); err == nil && msg.BallData != nil && !msg.IsHeartbeat() {
		dev := msg.DeviceID
		if dev == "" {
			dev = "gspro-log"
		}
		r.emitShot(event.SourceGSProLog, dev, "", event.ShotData{
			ShotNumber: msg.ShotNumber,
			Units:      msg.Units,
			Ball:       msg.BallData,
			Club:       msg.ClubData,
		}, raw)
		return
	}
	if resp, err := gspro.ParseResponse(raw); err == nil && resp.Code == 201 && resp.Player != nil {
		r.emitPlayerInfo(event.SourceGSProLog, "gspro-log", "",
			event.PlayerInfoData{Handed: resp.Player.Handed, Club: resp.Player.Club}, raw)
		return
	}
	// Unrecognized shape: log the first few verbatim so an unknown log
	// format can be diagnosed straight from the relay console.
	n := r.logUnmatched.Add(1)
	if n <= unmatchedLogMax {
		snippet := raw
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		r.log.Info("log JSON matched no known shape (not a shot or player info)",
			"n", n, "json", string(snippet))
		if n == unmatchedLogMax {
			r.log.Info("further unmatched log JSON suppressed; counts continue on the status page")
		}
	}
}

// watchLogTail mirrors the tailer's observable state into the status page.
func (r *Relay) watchLogTail(ctx context.Context, t *gclog.Tailer) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			found, bytes := t.FileFound(), t.BytesRead()
			r.status.update(func(st *statusSnapshot) {
				st.LogTailFileFound = found
				st.LogBytesRead = bytes
			})
		}
	}
}

func (r *Relay) noteHeartbeat() {
	now := time.Now()
	r.hbMu.Lock()
	r.lastHeartbeat = now
	r.gapFlagged = false
	r.hbMu.Unlock()
	r.status.update(func(st *statusSnapshot) { st.LastHeartbeatAt = now })
}

// heartbeatMonitor emits a single heartbeat_gap event per silence episode
// while an LM is connected — a liveness signal without flooding storage.
func (r *Relay) heartbeatMonitor(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r.sessMu.Lock()
		connected := r.sess != nil
		r.sessMu.Unlock()
		if !connected {
			continue
		}
		r.hbMu.Lock()
		silence := time.Since(r.lastHeartbeat)
		flag := !r.lastHeartbeat.IsZero() && silence > heartbeatGapAfter && !r.gapFlagged
		if flag {
			r.gapFlagged = true
		}
		r.hbMu.Unlock()
		if flag {
			r.emit(event.KindHeartbeatGap, "", event.HeartbeatGapData{SilenceSeconds: silence.Seconds()}, nil)
		}
	}
}
