// simcap-relay sits between a launch-monitor connector and GSPro Connect,
// transparently proxying gameplay traffic while capturing shot telemetry
// and shipping it to the simcap-telemetry server.
//
// Point the launch-monitor software at this relay (default :9210) instead
// of GSPro; the relay forwards to GSPro at 127.0.0.1:921.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"

	"github.com/austinellingwood/simcap-telemetry/internal/relay"
	"github.com/austinellingwood/simcap-telemetry/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("simcap-relay", version.Version)
		return
	}
	fs := flag.NewFlagSet("simcap-relay", flag.ExitOnError)
	cfg, err := relay.LoadConfig(fs, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}

	var out io.Writer = os.Stdout
	if cfg.LogFile != "" {
		f, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "log file:", err)
			os.Exit(1)
		}
		defer f.Close()
		out = io.MultiWriter(os.Stdout, f)
	}
	log := slog.New(slog.NewJSONHandler(out, nil))
	log.Info("simcap-relay starting", "version", version.Version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	r, err := relay.New(cfg, log)
	if err != nil {
		log.Error("startup failed", "err", err)
		os.Exit(1)
	}
	if err := r.Run(ctx); err != nil {
		log.Error("relay exited", "err", err)
		os.Exit(1)
	}
	log.Info("simcap-relay stopped")
}
