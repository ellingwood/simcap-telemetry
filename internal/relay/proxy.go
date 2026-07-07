package relay

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// session relays one launch-monitor connection to GSPro. The two byte
// pumps are the gameplay path and must never block on our code: each tees
// into a tapBuffer whose Write drops under backpressure, and the parsers
// run out of band on the tap side.
type session struct {
	relay  *Relay
	connID string
	lm     net.Conn
	gspro  net.Conn
	log    *slog.Logger

	mu         sync.Mutex
	deviceID   string
	lastHanded string
	lastClub   string
}

func (s *session) run() {
	s.relay.emit(event.KindConnOpen, "", event.ConnData{Reason: "lm connected: " + s.lm.RemoteAddr().String()}, nil)
	defer s.relay.emit(event.KindConnClose, "", event.ConnData{}, nil)

	lmTap := newTapBuffer()
	gsTap := newTapBuffer()

	var wg sync.WaitGroup
	wg.Add(4)
	go func() { // parser: LM → GSPro traffic
		defer wg.Done()
		s.parseLM(lmTap)
	}()
	go func() { // parser: GSPro → LM traffic
		defer wg.Done()
		s.parseGSPro(gsTap)
	}()
	go func() { // pump: LM → GSPro
		defer wg.Done()
		defer lmTap.Close()
		s.pump(s.gspro, s.lm, lmTap)
	}()
	go func() { // pump: GSPro → LM
		defer wg.Done()
		defer gsTap.Close()
		s.pump(s.lm, s.gspro, gsTap)
	}()
	wg.Wait()

	s.relay.status.update(func(st *statusSnapshot) {
		st.TapDroppedBytes += lmTap.Dropped() + gsTap.Dropped()
	})
}

// pump copies src→dst teeing into tap. When either side dies it closes
// both conns, which unblocks the sibling pump; the LM connector then
// reconnects on its own — the most honest failure mode.
func (s *session) pump(dst, src net.Conn, tap *tapBuffer) {
	_, err := io.Copy(dst, io.TeeReader(src, tap))
	if err != nil && !errors.Is(err, net.ErrClosed) {
		s.log.Debug("pump ended", "err", err)
	}
	s.lm.Close()
	s.gspro.Close()
}

func (s *session) parseLM(r io.Reader) {
	dec := gspro.NewStreamDecoder(r)
	for {
		raw, err := dec.Next()
		if err != nil {
			s.noteResyncs(dec)
			return
		}
		msg, perr := gspro.ParseLMMessage(raw)
		if perr != nil {
			continue
		}
		if msg.DeviceID != "" {
			s.mu.Lock()
			s.deviceID = msg.DeviceID
			s.mu.Unlock()
			s.relay.status.update(func(st *statusSnapshot) { st.DeviceID = msg.DeviceID })
		}
		switch {
		case msg.IsHeartbeat():
			s.relay.noteHeartbeat()
		case msg.IsShot():
			s.mu.Lock()
			data := event.ShotData{
				ShotNumber: msg.ShotNumber,
				Units:      msg.Units,
				Ball:       msg.BallData,
				Club:       msg.ClubData,
				GSProClub:  s.lastClub,
				Handed:     s.lastHanded,
			}
			dev := s.deviceID
			s.mu.Unlock()
			s.relay.emitFrom(event.KindShot, dev, s.connID, data, raw)
			s.relay.status.update(func(st *statusSnapshot) {
				st.ShotsCaptured++
				st.LastShotAt = time.Now()
			})
		}
	}
}

func (s *session) parseGSPro(r io.Reader) {
	dec := gspro.NewStreamDecoder(r)
	for {
		raw, err := dec.Next()
		if err != nil {
			s.noteResyncs(dec)
			return
		}
		resp, perr := gspro.ParseResponse(raw)
		if perr != nil || resp.Code != 201 || resp.Player == nil {
			continue
		}
		s.mu.Lock()
		s.lastHanded = resp.Player.Handed
		s.lastClub = resp.Player.Club
		dev := s.deviceID
		s.mu.Unlock()
		s.relay.emitFrom(event.KindPlayerInfo, dev, s.connID,
			event.PlayerInfoData{Handed: resp.Player.Handed, Club: resp.Player.Club}, raw)
		s.relay.status.update(func(st *statusSnapshot) {
			st.LastPlayerClub = resp.Player.Club
			st.LastPlayerHanded = resp.Player.Handed
		})
	}
}

func (s *session) noteResyncs(dec *gspro.StreamDecoder) {
	if n := dec.Resyncs(); n > 0 {
		s.relay.status.update(func(st *statusSnapshot) { st.DecoderResyncs += int64(n) })
	}
}
