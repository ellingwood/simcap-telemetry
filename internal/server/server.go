// Package server implements the simcap-telemetry server: HTTP ingest for
// relay batches, SQLite persistence, and the embedded analysis dashboard.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
	"github.com/austinellingwood/simcap-telemetry/internal/version"
)

type Server struct {
	cfg    Config
	log    *slog.Logger
	store  *store.Store
	apiKey string

	readyOnce sync.Once
	ready     chan struct{}
	boundAddr net.Addr
}

func New(cfg Config, st *store.Store, apiKey string, log *slog.Logger) *Server {
	return &Server{cfg: cfg, log: log, store: st, apiKey: apiKey, ready: make(chan struct{})}
}

// BoundAddr blocks until Run has bound its listener (useful with ":0").
func (s *Server) BoundAddr() net.Addr {
	<-s.ready
	return s.boundAddr
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/events", s.requireKey(s.handleIngest))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /statusz", func(w http.ResponseWriter, r *http.Request) {
		stats, err := s.store.Stats(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version": version.Version,
			"stats":   stats,
		})
	})
	s.webRoutes(mux)
	return mux
}

// Run serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return err
	}
	s.boundAddr = ln.Addr()
	s.readyOnce.Do(func() { close(s.ready) })
	s.log.Info("server listening", "addr", ln.Addr().String(), "db", s.cfg.DBPath())

	go s.sessionSweeper(ctx)

	srv := &http.Server{Handler: s.routes()}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// sessionSweeper closes idle sessions so ended_at gets set even when no
// further traffic arrives.
func (s *Server) sessionSweeper(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.store.CloseIdleSessions(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("session sweep failed", "err", err)
			}
		}
	}
}
