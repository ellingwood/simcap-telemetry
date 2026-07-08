// simcap-replay is the development harness for exercising the pipeline
// without a simulator. Three modes:
//
//	-as-gspro   run a fake GSPro Connect endpoint (acks shots, emits 201s)
//	-as-lm      act as a launch monitor: replay a wire capture or send
//	            synthetic shots to the relay
//	-as-relay   POST envelope JSONL (a spool segment) or a synthetic round
//	            to the server's ingest API
//	-as-gclog   append synthetic GSPro-Connect-style log lines to a file,
//	            exercising the relay's -gspro-log capture path (the
//	            Bushnell Launch Pro / native-connection story)
//
// A full local pipeline on one machine:
//
//	simcap-replay -as-gspro -listen 127.0.0.1:921
//	simcap-relay -listen :9210 -server http://localhost:8710 -api-key KEY
//	simcap-replay -as-lm -to 127.0.0.1:9210 -shots 20
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/austinellingwood/simcap-telemetry/internal/replaytool"
)

func main() {
	var (
		asGSPro = flag.Bool("as-gspro", false, "run a fake GSPro Connect endpoint")
		asLM    = flag.Bool("as-lm", false, "act as a launch monitor sending shots")
		asRelay = flag.Bool("as-relay", false, "POST envelope JSONL to the server")
		asGCLog = flag.Bool("as-gclog", false, "append synthetic GSPro-Connect-style log lines to -file")

		listen   = flag.String("listen", "127.0.0.1:921", "as-gspro: listen address")
		to       = flag.String("to", "", "as-lm: relay address (default 127.0.0.1:9210); as-relay: server URL (default http://localhost:8710)")
		file     = flag.String("file", "", "as-lm: wire-capture file to replay; as-relay: envelope JSONL file; as-gclog: log file to append to (required)")
		shots    = flag.Int("shots", 10, "as-lm/as-gclog: number of synthetic shots when no -file")
		interval = flag.Duration("interval", 0, "as-lm/as-gclog: delay between messages (default 2s synthetic, 0 for file)")
		apiKey   = flag.String("api-key", os.Getenv("SIMCAP_API_KEY"), "as-relay: server API key")
		holes    = flag.Int("holes", 18, "as-relay: holes in the synthetic round when no -file")
		rounds   = flag.Int("rounds", 1, "as-relay: number of synthetic rounds, spread over past weeks")
	)
	flag.Parse()

	var err error
	switch {
	case *asGSPro:
		err = replaytool.RunFakeGSPro(*listen)
	case *asLM:
		addr := *to
		if addr == "" {
			addr = "127.0.0.1:9210"
		}
		err = replaytool.RunLM(addr, *file, *shots, *interval)
	case *asRelay:
		url := *to
		if url == "" {
			url = "http://localhost:8710"
		}
		err = replaytool.RunRelay(url, *apiKey, *file, *holes, *rounds)
	case *asGCLog:
		if *file == "" {
			fmt.Fprintln(os.Stderr, "-as-gclog requires -file")
			os.Exit(2)
		}
		err = replaytool.RunGCLogGen(*file, *shots, *interval)
	default:
		fmt.Fprintln(os.Stderr, "one of -as-gspro, -as-lm, -as-relay, or -as-gclog is required")
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
