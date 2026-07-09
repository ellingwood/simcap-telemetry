package replaytool

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// RunGCLogGen appends synthetic GSPro-Connect-style log lines (timestamped
// prose with embedded shot / player-info JSON) to path, exercising the
// relay's -gspro-log capture path without a simulator. The file is created
// if missing, mimicking GSPro starting up after the relay.
func RunGCLogGen(path string, shots int, interval time.Duration) error {
	if interval == 0 {
		interval = 2 * time.Second
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	line := func(format string, args ...any) error {
		stamp := time.Now().Format("2006-01-02 15:04:05.000")
		_, err := fmt.Fprintf(f, "%s [INFO] %s\n", stamp, fmt.Sprintf(format, args...))
		return err
	}

	if err := line("Device connected: Bushnell Launch Pro (synthetic)"); err != nil {
		return err
	}
	resp, _ := json.Marshal(gspro.Response{Code: 201, Message: "GSPro Player Information",
		Player: &gspro.Player{Handed: "RH", Club: "DR"}})
	if err := line("Sending player info: %s", resp); err != nil {
		return err
	}

	gen := newSynth(time.Now())
	for i := 1; i <= shots; i++ {
		msg := gen.lmShot(i)
		msg.DeviceID = "Bushnell Launch Pro"
		var err error
		// Rotate through the shapes the extractor supports: the real
		// ForesightForm array format (as captured from a Bushnell
		// ConnectDebug.txt), embedded single-line JSON, and pretty JSON.
		switch i % 3 {
		case 1:
			err = foresightLine(f, msg.BallData)
		case 2:
			var b []byte
			if b, err = json.Marshal(msg); err == nil {
				err = line("Ball data received: %s", b)
			}
		case 0:
			var pretty []byte
			if pretty, err = json.MarshalIndent(msg, "", "  "); err == nil {
				err = line("Ball data received:\n%s", pretty)
			}
		}
		if err != nil {
			return err
		}
		fmt.Println("-> log shot", i)
		time.Sleep(interval)
	}
	return nil
}

// foresightLine mimics GSPro Connect's real ForesightForm shot entry:
// [BallSpeed, VLA, HLA, SideSpin, TotalSpin, BackSpin, SpinAxis, Carry].
func foresightLine(f *os.File, b *gspro.BallData) error {
	axisRad := float64(b.SpinAxis) * math.Pi / 180
	total := float64(b.TotalSpin)
	side := total * math.Sin(axisRad)
	back := total * math.Cos(axisRad)
	stamp := time.Now().Format("2006-01-02 15:04:05,000")
	_, err := fmt.Fprintf(f,
		"%s [1] INFO VGPconnect.ForesightForm [(null)] - Sending Shot\r\n"+
			"%s [1] INFO VGPconnect.ForesightForm [(null)] - Logging ball data IMMEDIATELY before sending to GSPro\r\n"+
			"%s [1] INFO VGPconnect.ForesightForm [(null)] - [%.7g,%.7g,%.7g,%.1f,%.7g,%.1f,%.7g,0.0]\r\n",
		stamp, stamp, stamp,
		float64(b.Speed), float64(b.VLA), float64(b.HLA), side, total, back, float64(b.SpinAxis))
	return err
}
