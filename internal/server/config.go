package server

import (
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the server's runtime configuration.
// Precedence: flags > SIMCAP_* env vars > TOML file > defaults.
type Config struct {
	ListenAddr        string `toml:"listen_addr"`
	DataDir           string `toml:"data_dir"`
	APIKey            string `toml:"api_key"`
	SessionGapMinutes int    `toml:"session_gap_minutes"`
}

func (c Config) SessionGap() time.Duration {
	return time.Duration(c.SessionGapMinutes) * time.Minute
}

func (c Config) DBPath() string { return filepath.Join(c.DataDir, "telemetry.db") }

// DefaultDataDir is ~/Library/Application Support/simcap-telemetry on
// macOS and a sensible per-OS equivalent elsewhere.
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "simcap-telemetry-data"
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "simcap-telemetry")
	case "windows":
		if d := os.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, "simcap-telemetry")
		}
		return filepath.Join(home, "simcap-telemetry")
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, "simcap-telemetry")
		}
		return filepath.Join(home, ".local", "share", "simcap-telemetry")
	}
}

func DefaultConfig() Config {
	return Config{
		ListenAddr:        ":8710",
		DataDir:           DefaultDataDir(),
		SessionGapMinutes: 45,
	}
}

// LoadConfig resolves configuration. The -config flag names a TOML file
// (default <data-dir>/config.toml; missing file is fine unless explicit).
func LoadConfig(fs *flag.FlagSet, args []string) (Config, error) {
	cfg := DefaultConfig()

	pre := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
	pre.SetOutput(nopWriter{})
	pre.Usage = func() {}
	defaultPath := filepath.Join(cfg.DataDir, "config.toml")
	configPath := pre.String("config", defaultPath, "")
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

	for env, dst := range map[string]*string{
		"SIMCAP_LISTEN_ADDR": &cfg.ListenAddr,
		"SIMCAP_DATA_DIR":    &cfg.DataDir,
		"SIMCAP_API_KEY":     &cfg.APIKey,
	} {
		if v, ok := os.LookupEnv(env); ok {
			*dst = v
		}
	}

	fs.String("config", *configPath, "path to TOML config file")
	registerFlags(fs, &cfg)
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func registerFlags(fs *flag.FlagSet, cfg *Config) {
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "directory for the database and generated config")
	fs.StringVar(&cfg.APIKey, "api-key", cfg.APIKey, "ingest API key")
	fs.IntVar(&cfg.SessionGapMinutes, "session-gap", cfg.SessionGapMinutes, "idle minutes before a new session starts")
}

// GenerateKey returns a fresh 32-byte base64url API key.
func GenerateKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// EnsureAPIKey returns cfg.APIKey, or generates one and persists it to
// <data-dir>/api_key so restarts keep the same key. The relay config gets
// this value pasted into it once.
func EnsureAPIKey(cfg *Config) (string, error) {
	if cfg.APIKey != "" {
		return cfg.APIKey, nil
	}
	path := filepath.Join(cfg.DataDir, "api_key")
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		cfg.APIKey = string(b)
		return cfg.APIKey, nil
	}
	key := GenerateKey()
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		return "", err
	}
	cfg.APIKey = key
	return key, nil
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
