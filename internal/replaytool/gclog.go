package replaytool

import (
	"encoding/json"
	"fmt"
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
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		// Alternate single-line and pretty-printed entries: the real log
		// shape is unknown until sim day, so the tailer must handle both.
		if i%2 == 0 {
			var pretty []byte
			pretty, err = json.MarshalIndent(msg, "", "  ")
			if err == nil {
				err = line("Ball data received:\n%s", pretty)
			}
		} else {
			err = line("Ball data received: %s", b)
		}
		if err != nil {
			return err
		}
		fmt.Println("-> log shot", i)
		time.Sleep(interval)
	}
	return nil
}
