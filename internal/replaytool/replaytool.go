// Package replaytool implements the simcap-replay development harness:
// fake endpoints and data generators for exercising the relay and server
// without a simulator.
package replaytool

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// RunFakeGSPro serves a minimal GSPro Connect endpoint: acks every message,
// sends a 201 on connect and a club-change 201 every few shots so relay
// player-context capture can be exercised.
func RunFakeGSPro(listen string) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	fmt.Println("fake GSPro listening on", listen)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		fmt.Println("connection from", conn.RemoteAddr())
		go serveGSPro(conn)
	}
}

var clubRotation = []string{"DR", "3W", "5I", "7I", "9I", "PW", "SW", "PT"}

func serveGSPro(conn net.Conn) {
	defer conn.Close()
	send := func(resp gspro.Response) {
		b, _ := json.Marshal(resp)
		conn.Write(b)
	}
	send(gspro.Response{Code: 201, Message: "GSPro Player Information",
		Player: &gspro.Player{Handed: "RH", Club: "DR"}})

	dec := gspro.NewStreamDecoder(conn)
	shotCount := 0
	for {
		raw, err := dec.Next()
		if err != nil {
			fmt.Println("connection closed:", conn.RemoteAddr())
			return
		}
		msg, perr := gspro.ParseLMMessage(raw)
		if perr != nil {
			continue
		}
		if msg.IsHeartbeat() {
			send(gspro.Response{Code: 200, Message: "Heartbeat"})
			continue
		}
		if msg.IsShot() {
			shotCount++
			fmt.Printf("shot %d: ball %.1f mph, carry %.1f\n",
				msg.ShotNumber, float64(msg.BallData.Speed), float64(msg.BallData.CarryDistance))
			send(gspro.Response{Code: 200, Message: "Shot received"})
			if shotCount%3 == 0 {
				club := clubRotation[(shotCount/3)%len(clubRotation)]
				send(gspro.Response{Code: 201, Message: "GSPro Player Information",
					Player: &gspro.Player{Handed: "RH", Club: club}})
			}
			continue
		}
		send(gspro.Response{Code: 200, Message: "OK"})
	}
}

// RunLM acts as a launch monitor: replays a wire-capture file (concatenated
// JSON values) or sends synthetic shots, printing GSPro's responses.
func RunLM(addr, file string, shots int, interval time.Duration) error {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Println("connected to", addr)

	go func() {
		dec := gspro.NewStreamDecoder(conn)
		for {
			raw, err := dec.Next()
			if err != nil {
				return
			}
			fmt.Println("<-", string(bytes.TrimSpace(raw)))
		}
	}()

	if file != "" {
		if interval == 0 {
			interval = 250 * time.Millisecond
		}
		return replayWireFile(conn, file, interval)
	}
	if interval == 0 {
		interval = 2 * time.Second
	}
	gen := newSynth(time.Now())
	for i := 1; i <= shots; i++ {
		msg := gen.lmShot(i)
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		if _, err := conn.Write(b); err != nil {
			return err
		}
		fmt.Println("-> shot", i)
		time.Sleep(interval)
	}
	return nil
}

func replayWireFile(conn net.Conn, file string, interval time.Duration) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := gspro.NewStreamDecoder(f)
	n := 0
	for {
		raw, err := dec.Next()
		if err != nil {
			fmt.Printf("replayed %d messages\n", n)
			return nil
		}
		if _, err := conn.Write(raw); err != nil {
			return err
		}
		n++
		time.Sleep(interval)
	}
}

// RunRelay ships envelopes to the server's ingest API: either an existing
// spool JSONL file or synthetic rounds (the dashboard seeder). rounds > 1
// spreads sessions over past weeks so trends have history.
func RunRelay(serverURL, apiKey, file string, holes, rounds int) error {
	var envs []event.Envelope
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e event.Envelope
			if err := json.Unmarshal(sc.Bytes(), &e); err == nil && e.ID != "" {
				envs = append(envs, e)
			}
		}
		if err := sc.Err(); err != nil {
			return err
		}
	} else {
		if rounds < 1 {
			rounds = 1
		}
		for i := rounds - 1; i >= 0; i-- {
			end := time.Now().Add(-time.Duration(i) * 80 * time.Hour)
			envs = append(envs, SyntheticRound(end, holes)...)
		}
	}
	fmt.Printf("shipping %d events to %s\n", len(envs), serverURL)

	client := &http.Client{Timeout: 15 * time.Second}
	for start := 0; start < len(envs); start += 100 {
		end := min(start+100, len(envs))
		body, err := json.Marshal(event.Batch{
			BatchID: event.NewID(),
			SentAt:  time.Now(),
			Events:  envs[start:end],
		})
		if err != nil {
			return err
		}
		req, err := http.NewRequest(http.MethodPost, serverURL+"/api/v1/events", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		var br event.BatchResponse
		json.NewDecoder(resp.Body).Decode(&br)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return fmt.Errorf("server returned %s", resp.Status)
		}
		fmt.Printf("batch %d-%d: accepted %d, duplicates %d\n", start, end-1, br.Accepted, br.Duplicates)
	}
	return nil
}
