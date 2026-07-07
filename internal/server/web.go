package server

import "net/http"

// webRoutes mounts the dashboard. Placeholder until the web UI lands.
func (s *Server) webRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("simcap-telemetry server. Dashboard coming in Phase 3.\n"))
	})
}
