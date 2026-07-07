package gspro

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// chunkReader returns its data in fixed-size chunks to simulate TCP
// fragmentation.
type chunkReader struct {
	data []byte
	n    int
	pos  int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	end := min(c.pos+c.n, len(c.data))
	n := copy(p, c.data[c.pos:end])
	c.pos += n
	return n, nil
}

const shotJSON = `{
  "DeviceID": "Uneekor",
  "Units": "Yards",
  "ShotNumber": 12,
  "APIversion": "1",
  "BallData": {
    "Speed": 147.1,
    "SpinAxis": -3.2,
    "TotalSpin": 2450.0,
    "HLA": 1.4,
    "VLA": 13.1,
    "CarryDistance": 231.5
  },
  "ClubData": {
    "Speed": 101.2,
    "Path": 2.1
  },
  "ShotDataOptions": {
    "ContainsBallData": true,
    "ContainsClubData": true
  }
}`

const heartbeatJSON = `{"DeviceID":"Uneekor","APIversion":"1","ShotNumber":0,"ShotDataOptions":{"ContainsBallData":false,"ContainsClubData":false,"IsHeartBeat":true}}`

func decodeAll(t *testing.T, r io.Reader) []json.RawMessage {
	t.Helper()
	d := NewStreamDecoder(r)
	var out []json.RawMessage
	for {
		raw, err := d.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		out = append(out, raw)
	}
}

func TestDecodeConcatenated(t *testing.T) {
	// Two messages back-to-back in one buffer, plus pretty-printed form
	// and interleaved whitespace/newlines.
	input := shotJSON + heartbeatJSON + "\n\n" + shotJSON + "\r\n"
	msgs := decodeAll(t, strings.NewReader(input))
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3", len(msgs))
	}
	m, err := ParseLMMessage(msgs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !m.IsShot() || m.ShotNumber != 12 || float64(m.BallData.Speed) != 147.1 {
		t.Fatalf("bad shot decode: %+v", m)
	}
	hb, err := ParseLMMessage(msgs[1])
	if err != nil {
		t.Fatal(err)
	}
	if !hb.IsHeartbeat() || hb.IsShot() {
		t.Fatalf("heartbeat not detected: %+v", hb)
	}
}

func TestDecodeFragmented(t *testing.T) {
	// One object split across many tiny reads.
	for _, n := range []int{1, 3, 7, 16} {
		msgs := decodeAll(t, &chunkReader{data: []byte(shotJSON + heartbeatJSON), n: n})
		if len(msgs) != 2 {
			t.Fatalf("chunk=%d: got %d messages, want 2", n, len(msgs))
		}
	}
}

func TestResyncAfterGarbage(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  int
	}{
		{"torn message then good", `{"DeviceID":"X","ShotNu` + "GARBAGE" + heartbeatJSON, 1},
		{"leading garbage", "hello world" + heartbeatJSON, 1},
		{"garbage between", heartbeatJSON + ")(*&^" + heartbeatJSON, 2},
		{"bad open brace", `{{{` + heartbeatJSON, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := NewStreamDecoder(strings.NewReader(tc.input))
			var got int
			for {
				raw, err := d.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("Next: %v", err)
				}
				if m, err := ParseLMMessage(raw); err == nil && m.IsHeartbeat() {
					got++
				}
			}
			if got != tc.want {
				t.Fatalf("got %d heartbeats, want %d", got, tc.want)
			}
			if d.Resyncs() == 0 {
				t.Fatal("expected at least one resync")
			}
		})
	}
}

func TestFlexNumbersAsStrings(t *testing.T) {
	raw := `{"DeviceID":"X","ShotNumber":1,"APIversion":"1","BallData":{"Speed":"142.5","HLA":"-1.2","VLA":11,"TotalSpin":""},"ShotDataOptions":{"ContainsBallData":true,"ContainsClubData":false}}`
	m, err := ParseLMMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if float64(m.BallData.Speed) != 142.5 || float64(m.BallData.HLA) != -1.2 || float64(m.BallData.VLA) != 11 {
		t.Fatalf("flex decode wrong: %+v", m.BallData)
	}
}

func TestParseResponse(t *testing.T) {
	r, err := ParseResponse([]byte(`{"Code":201,"Message":"GSPro Player Information","Player":{"Handed":"RH","Club":"DR"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != 201 || r.Player == nil || r.Player.Club != "DR" {
		t.Fatalf("bad response: %+v", r)
	}
	ack, err := ParseResponse([]byte(`{"Code":200,"Message":"Shot received"}`))
	if err != nil {
		t.Fatal(err)
	}
	if ack.Code != 200 || ack.Player != nil {
		t.Fatalf("bad ack: %+v", ack)
	}
}

func TestUnknownFieldsIgnored(t *testing.T) {
	raw := `{"DeviceID":"X","ShotNumber":1,"APIversion":"2","FutureField":{"a":1},"ShotDataOptions":{"ContainsBallData":false,"ContainsClubData":false,"NewOption":true}}`
	if _, err := ParseLMMessage([]byte(raw)); err != nil {
		t.Fatalf("unknown fields should not error: %v", err)
	}
}
