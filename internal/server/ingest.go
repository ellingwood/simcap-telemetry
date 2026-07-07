package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
)

const maxBatchBytes = 8 << 20 // a batch of 100 raw-bearing events is well under this

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	var batch event.Batch
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBatchBytes))
	if err := dec.Decode(&batch); err != nil {
		http.Error(w, "bad batch: "+err.Error(), http.StatusBadRequest)
		return
	}
	accepted, duplicates, err := s.store.IngestBatch(r.Context(), batch)
	if err != nil {
		s.log.Error("ingest failed", "batch", batch.BatchID, "err", err)
		http.Error(w, "ingest failed", http.StatusInternalServerError)
		return
	}
	if accepted > 0 {
		s.log.Info("ingested", "events", accepted, "duplicates", duplicates)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(event.BatchResponse{Accepted: accepted, Duplicates: duplicates})
}

// requireKey guards ingest (and any future write API) with constant-time
// comparison of a single static bearer key.
func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		want := "Bearer " + s.apiKey
		if s.apiKey == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}
