package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/relay/spool"
)

const (
	batchMax   = 100
	flushEvery = 10 * time.Second
	backoffMin = time.Second
	backoffMax = 30 * time.Second
)

// Shipper drains the spool to the server in HTTP batches: at-least-once
// delivery, cursor advanced only after a 2xx, exponential backoff while
// the server is unreachable. Spool appends nudge it awake so shots reach
// the dashboard within a second or two.
type Shipper struct {
	url    string
	key    string
	spool  *spool.Spool
	status *Status
	log    *slog.Logger
	client *http.Client
}

func NewShipper(serverURL, apiKey string, sp *spool.Spool, st *Status, log *slog.Logger) *Shipper {
	return &Shipper{
		url:    serverURL + "/api/v1/events",
		key:    apiKey,
		spool:  sp,
		status: st,
		log:    log,
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (s *Shipper) Run(ctx context.Context) {
	backoff := backoffMin
	for {
		batch, ack, err := s.spool.NextBatch(batchMax)
		if err != nil {
			s.log.Error("spool read failed", "err", err)
			if !sleep(ctx, backoff) {
				return
			}
			continue
		}
		if len(batch) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-s.spool.Notify():
			case <-time.After(flushEvery):
			}
			continue
		}
		if err := s.send(ctx, batch); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.Warn("upload failed", "events", len(batch), "backoff", backoff, "err", err)
			s.status.update(func(st *statusSnapshot) { st.LastUploadError = err.Error() })
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, backoffMax)
			continue
		}
		backoff = backoffMin
		if err := ack(); err != nil {
			s.log.Error("cursor ack failed", "err", err)
		}
		s.status.update(func(st *statusSnapshot) {
			st.LastUploadAt = time.Now()
			st.LastUploadError = ""
			st.EventsUploaded += int64(len(batch))
		})
	}
}

func (s *Shipper) send(ctx context.Context, events []event.Envelope) error {
	body, err := json.Marshal(event.Batch{
		BatchID: event.NewID(),
		SentAt:  time.Now(),
		Events:  events,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.key)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("server returned %s", resp.Status)
	}
	var br event.BatchResponse
	if err := json.NewDecoder(resp.Body).Decode(&br); err == nil && br.Duplicates > 0 {
		s.log.Debug("server deduped events", "duplicates", br.Duplicates)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
