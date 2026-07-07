// simcap-server receives telemetry from simcap-relay, persists it to
// SQLite, and serves the analysis dashboard.
//
// Subcommands:
//
//	gen-key    print a fresh API key and exit
//	version    print the build version and exit
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	"github.com/austinellingwood/simcap-telemetry/internal/server"
	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
	"github.com/austinellingwood/simcap-telemetry/internal/version"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "gen-key":
			fmt.Println(server.GenerateKey())
			return
		case "version":
			fmt.Println("simcap-server", version.Version)
			return
		}
	}

	fs := flag.NewFlagSet("simcap-server", flag.ExitOnError)
	cfg, err := server.LoadConfig(fs, args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		log.Error("data dir", "err", err)
		os.Exit(1)
	}
	apiKey, err := server.EnsureAPIKey(&cfg)
	if err != nil {
		log.Error("api key", "err", err)
		os.Exit(1)
	}
	log.Info("simcap-server starting", "version", version.Version, "data_dir", cfg.DataDir)
	fmt.Fprintf(os.Stderr, "API key (paste into the relay's config.toml as api_key): %s\n", apiKey)

	st, err := store.Open(cfg.DBPath(), cfg.SessionGap())
	if err != nil {
		log.Error("store open failed", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	srv := server.New(cfg, st, apiKey, log)
	if err := srv.Run(ctx); err != nil {
		log.Error("server exited", "err", err)
		os.Exit(1)
	}
	log.Info("simcap-server stopped")
}
