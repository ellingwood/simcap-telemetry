// Package gsprotest provides fake GSPro and launch-monitor endpoints for
// exercising the relay without a simulator. The fakes record every byte
// they see so tests can assert the relay's byte-level transparency.
package gsprotest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// FakeGSPro is a scriptable stand-in for GSPro Connect. It acks every
// parsed launch-monitor message with Code 200 (when AutoAck) and can send
// arbitrary responses (e.g. 201 player info) on demand.
type FakeGSPro struct {
	ln      net.Listener
	AutoAck bool

	mu       sync.Mutex
	received bytes.Buffer
	sent     bytes.Buffer
	conns    []net.Conn
	closed   bool
}

func NewFakeGSPro(autoAck bool) (*FakeGSPro, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	g := &FakeGSPro{ln: ln, AutoAck: autoAck}
	go g.acceptLoop()
	return g, nil
}

func (g *FakeGSPro) Addr() string { return g.ln.Addr().String() }

func (g *FakeGSPro) acceptLoop() {
	for {
		conn, err := g.ln.Accept()
		if err != nil {
			return
		}
		g.mu.Lock()
		if g.closed {
			g.mu.Unlock()
			conn.Close()
			return
		}
		g.conns = append(g.conns, conn)
		g.mu.Unlock()
		go g.serve(conn)
	}
}

func (g *FakeGSPro) serve(conn net.Conn) {
	tee := io.TeeReader(conn, writerFunc(func(p []byte) (int, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.received.Write(p)
	}))
	dec := gspro.NewStreamDecoder(tee)
	for {
		raw, err := dec.Next()
		if err != nil {
			return
		}
		if !g.AutoAck {
			continue
		}
		msg, perr := gspro.ParseLMMessage(raw)
		code, text := 200, "Shot received"
		if perr == nil && msg.IsHeartbeat() {
			text = "Heartbeat"
		}
		_ = g.send(conn, gspro.Response{Code: code, Message: text})
	}
}

// Send writes a response on the most recent connection.
func (g *FakeGSPro) Send(resp gspro.Response) error {
	g.mu.Lock()
	var conn net.Conn
	if n := len(g.conns); n > 0 {
		conn = g.conns[n-1]
	}
	g.mu.Unlock()
	if conn == nil {
		return fmt.Errorf("no active connection")
	}
	return g.send(conn, resp)
}

func (g *FakeGSPro) send(conn net.Conn, resp gspro.Response) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.sent.Write(b)
	g.mu.Unlock()
	_, err = conn.Write(b)
	return err
}

// Received returns every byte read from launch-monitor connections so far.
func (g *FakeGSPro) Received() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	return bytes.Clone(g.received.Bytes())
}

// Sent returns every byte written to launch-monitor connections so far.
func (g *FakeGSPro) Sent() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	return bytes.Clone(g.sent.Bytes())
}

// DropConns closes live connections without stopping the listener,
// simulating a GSPro restart.
func (g *FakeGSPro) DropConns() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		c.Close()
	}
	g.conns = nil
}

func (g *FakeGSPro) Close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	g.ln.Close()
	g.DropConns()
}

// FakeLM is a stand-in for a launch-monitor connector.
type FakeLM struct {
	conn net.Conn

	mu        sync.Mutex
	responses bytes.Buffer
	sent      bytes.Buffer
}

func DialLM(addr string) (*FakeLM, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	lm := &FakeLM{conn: conn}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				lm.mu.Lock()
				lm.responses.Write(buf[:n])
				lm.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	return lm, nil
}

// SendRaw writes bytes verbatim (including garbage, for chaos tests).
func (l *FakeLM) SendRaw(b []byte) error {
	l.mu.Lock()
	l.sent.Write(b)
	l.mu.Unlock()
	_, err := l.conn.Write(b)
	return err
}

// SendShot writes a well-formed shot message.
func (l *FakeLM) SendShot(shotNumber int, ballSpeed float64) error {
	m := gspro.LMMessage{
		DeviceID:   "FakeLM",
		Units:      "Yards",
		ShotNumber: shotNumber,
		APIVersion: "1",
		BallData: &gspro.BallData{
			Speed: gspro.Flex(ballSpeed), SpinAxis: -2, TotalSpin: 2600,
			HLA: 1.1, VLA: 12.5, CarryDistance: 230,
		},
		ClubData: &gspro.ClubData{Speed: 98, Path: 1.2},
		ShotDataOptions: gspro.ShotDataOptions{
			ContainsBallData: true,
			ContainsClubData: true,
		},
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return l.SendRaw(b)
}

// SendHeartbeat writes a keepalive message.
func (l *FakeLM) SendHeartbeat() error {
	hb := true
	m := gspro.LMMessage{
		DeviceID:   "FakeLM",
		APIVersion: "1",
		ShotDataOptions: gspro.ShotDataOptions{
			IsHeartBeat: &hb,
		},
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return l.SendRaw(b)
}

// Sent returns every byte this LM has written.
func (l *FakeLM) Sent() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.sent.Bytes())
}

// Responses returns every byte received back from the relay/GSPro.
func (l *FakeLM) Responses() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Clone(l.responses.Bytes())
}

func (l *FakeLM) Close() { l.conn.Close() }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
