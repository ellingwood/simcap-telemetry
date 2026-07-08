package relay

import (
	"flag"
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
)

// Config is the relay's runtime configuration.
// Precedence: flags > SIMCAP_* env vars > TOML file > defaults.
type Config struct {
	// ListenAddr is where the launch-monitor connector should connect
	// (instead of GSPro directly).
	ListenAddr string `toml:"listen_addr"`
	// GSProAddr is the real GSPro Connect endpoint the relay dials.
	GSProAddr string `toml:"gspro_addr"`
	// ServerURL is the base URL of the simcap-telemetry server (e.g.
	// "http://192.168.1.20:8710"). Empty disables shipping (capture-only).
	ServerURL string `toml:"server_url"`
	APIKey    string `toml:"api_key"`
	SpoolDir  string `toml:"spool_dir"`
	// StatusAddr serves the local status page; loopback only by default.
	StatusAddr string `toml:"status_addr"`
	// LogFile, if set, duplicates logs to a file (in addition to stdout).
	LogFile string `toml:"log_file"`
	// GSProLog, if set, tails this GSPro / GSPro Connect log file and
	// captures shots embedded in it. This is the capture path for launch
	// monitors GSPro connects to natively (Bushnell Launch Pro, Foresight
	// devices), which never touch the Open Connect proxy. Safe to leave on
	// alongside the proxy: identical shots seen by both are deduplicated.
	GSProLog string `toml:"gspro_log"`
}

func DefaultConfig() Config {
	return Config{
		ListenAddr: ":9210",
		GSProAddr:  "127.0.0.1:921",
		SpoolDir:   "spool",
		StatusAddr: "127.0.0.1:9211",
	}
}

// LoadConfig resolves configuration from the given flag set and arguments.
// The -config flag names a TOML file (default "config.toml", missing file
// is fine unless explicitly given).
func LoadConfig(fs *flag.FlagSet, args []string) (Config, error) {
	cfg := DefaultConfig()

	// Pre-scan for -config so file values become flag defaults.
	pre := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
	pre.SetOutput(nopWriter{})
	pre.Usage = func() {}
	configPath := pre.String("config", "config.toml", "")
	// Register the rest so pre-parse doesn't error on unknown flags.
	var scratch Config
	registerFlags(pre, &scratch)
	_ = pre.Parse(args)

	explicit := false
	pre.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicit = true
		}
	})
	if _, err := toml.DecodeFile(*configPath, &cfg); err != nil {
		if explicit || !os.IsNotExist(err) {
			return cfg, fmt.Errorf("config file %s: %w", *configPath, err)
		}
	}

	applyEnv(&cfg)

	fs.String("config", *configPath, "path to TOML config file")
	registerFlags(fs, &cfg)
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func registerFlags(fs *flag.FlagSet, cfg *Config) {
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "address the LM connector should dial")
	fs.StringVar(&cfg.GSProAddr, "gspro", cfg.GSProAddr, "GSPro Connect address to forward to")
	fs.StringVar(&cfg.ServerURL, "server", cfg.ServerURL, "telemetry server base URL (empty = capture only)")
	fs.StringVar(&cfg.APIKey, "api-key", cfg.APIKey, "telemetry server API key")
	fs.StringVar(&cfg.SpoolDir, "spool", cfg.SpoolDir, "directory for the disk spool")
	fs.StringVar(&cfg.StatusAddr, "status", cfg.StatusAddr, "local status page address")
	fs.StringVar(&cfg.LogFile, "log-file", cfg.LogFile, "also write logs to this file")
	fs.StringVar(&cfg.GSProLog, "gspro-log", cfg.GSProLog, "GSPro/GSPro Connect log file to tail for natively-connected LMs (e.g. Bushnell Launch Pro)")
}

func applyEnv(cfg *Config) {
	for env, dst := range map[string]*string{
		"SIMCAP_LISTEN_ADDR": &cfg.ListenAddr,
		"SIMCAP_GSPRO_ADDR":  &cfg.GSProAddr,
		"SIMCAP_SERVER_URL":  &cfg.ServerURL,
		"SIMCAP_API_KEY":     &cfg.APIKey,
		"SIMCAP_SPOOL_DIR":   &cfg.SpoolDir,
		"SIMCAP_STATUS_ADDR": &cfg.StatusAddr,
		"SIMCAP_LOG_FILE":    &cfg.LogFile,
		"SIMCAP_GSPRO_LOG":   &cfg.GSProLog,
	} {
		if v, ok := os.LookupEnv(env); ok {
			*dst = v
		}
	}
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
