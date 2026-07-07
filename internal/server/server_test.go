package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/replaytool"
	"github.com/austinellingwood/simcap-telemetry/internal/server/store"
)

func testServer(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), 45*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := New(DefaultConfig(), st, "test-key", slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return srv, st
}

func post(t *testing.T, url, key string, batch event.Batch) *http.Response {
	t.Helper()
	body, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url+"/api/v1/events", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestIngestEndpoint(t *testing.T) {
	srv, _ := testServer(t)
	envs := replaytool.SyntheticRound(time.Now(), 3)
	batch := event.Batch{BatchID: event.NewID(), SentAt: time.Now(), Events: envs}

	// Wrong key rejected.
	resp := post(t, srv.URL, "wrong", batch)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key: %s", resp.Status)
	}
	// No key rejected.
	resp = post(t, srv.URL, "", batch)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no key: %s", resp.Status)
	}

	resp = post(t, srv.URL, "test-key", batch)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ingest: %s", resp.Status)
	}
	var br event.BatchResponse
	if err := json.NewDecoder(resp.Body).Decode(&br); err != nil {
		t.Fatal(err)
	}
	if br.Accepted != len(envs) || br.Duplicates != 0 {
		t.Fatalf("response: %+v (want %d accepted)", br, len(envs))
	}

	// Replay: all duplicates.
	resp2 := post(t, srv.URL, "test-key", batch)
	defer resp2.Body.Close()
	var br2 event.BatchResponse
	json.NewDecoder(resp2.Body).Decode(&br2)
	if br2.Accepted != 0 || br2.Duplicates != len(envs) {
		t.Fatalf("replay response: %+v", br2)
	}
}

func TestHealthAndStatus(t *testing.T) {
	srv, _ := testServer(t)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: %s", resp.Status)
	}
	resp, err = http.Get(srv.URL + "/statusz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["stats"] == nil {
		t.Fatalf("statusz missing stats: %v", got)
	}
}
