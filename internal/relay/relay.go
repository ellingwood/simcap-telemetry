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
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/relay/spool"
)

const heartbeatGapAfter = 30 * time.Second

type Relay struct {
	cfg    Config
	log    *slog.Logger
	spool  *spool.Spool
	status *Status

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
	r.status = NewStatus(sp.PendingBytes)
	r.status.update(func(st *statusSnapshot) { st.ShippingEnabled = cfg.ServerURL != "" })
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
	r.emitFrom(kind, "", connID, data, raw)
}

// emitFrom spools an event. Spool failures are logged, never propagated —
// capture is best-effort by design, gameplay is not.
func (r *Relay) emitFrom(kind event.Kind, deviceID, connID string, data any, raw json.RawMessage) {
	env, err := event.New(kind, r.nextSeq(), deviceID, connID, data, raw)
	if err != nil {
		r.log.Error("marshal event", "kind", kind, "err", err)
		return
	}
	if err := r.spool.Append(env); err != nil {
		r.log.Error("spool append failed", "kind", kind, "err", err)
		return
	}
	r.status.update(func(st *statusSnapshot) { st.EventsCaptured++ })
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
