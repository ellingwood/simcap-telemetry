// Package event defines the versioned envelope the relay ships to the
// server. The envelope is the contract between the two binaries: typed
// fields are best-effort convenience, the raw wire JSON is the durable
// source of truth.
package event

import (
	"encoding/json"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// EnvelopeVersion is the current envelope schema version.
const EnvelopeVersion = 1

type Kind string

const (
	KindShot         Kind = "shot"
	KindPlayerInfo   Kind = "player_info"
	KindConnOpen     Kind = "conn_open"
	KindConnClose    Kind = "conn_close"
	KindHeartbeatGap Kind = "heartbeat_gap"
)

// Capture sources. Proxy is the Open Connect relay path (Uneekor and any
// LM whose connector dials GSPro's API port); GSProLog is the log-tail
// path for LMs that GSPro connects to natively (Bushnell Launch Pro,
// Foresight), where no connector traffic ever crosses the relay.
const (
	SourceProxy    = "proxy"
	SourceGSProLog = "gspro_log"
)

// Envelope wraps one captured event for shipping and storage.
type Envelope struct {
	// ID is a client-generated ULID and the end-to-end idempotency key.
	ID   string `json:"id"`
	V    int    `json:"v"`
	Kind Kind   `json:"kind"`
	// ClientTS is when the relay observed the event (authoritative for
	// ordering/analysis; the server additionally stamps received_at).
	ClientTS time.Time `json:"client_ts"`
	// Seq is a monotonic per-relay-process counter for loss/reorder
	// detection independent of clocks.
	Seq      uint64 `json:"seq"`
	// Source is the capture path that observed the event (SourceProxy,
	// SourceGSProLog). Empty means SourceProxy (pre-source envelopes).
	Source   string `json:"source,omitempty"`
	DeviceID string `json:"device_id,omitempty"`
	// ConnID identifies the launch-monitor connection this event was
	// observed on (one ULID per accepted LM connection).
	ConnID string          `json:"conn_id,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	// Raw is the verbatim JSON as it crossed the wire, when applicable.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// ShotData is the typed payload for KindShot.
type ShotData struct {
	ShotNumber int             `json:"shot_number"`
	Units      string          `json:"units,omitempty"`
	Ball       *gspro.BallData `json:"ball,omitempty"`
	Club       *gspro.ClubData `json:"club,omitempty"`
	// GSProClub/Handed carry the player context from the most recent
	// Code-201 response seen before this shot, if any.
	GSProClub string `json:"gspro_club,omitempty"`
	Handed    string `json:"handed,omitempty"`
}

// PlayerInfoData is the typed payload for KindPlayerInfo.
type PlayerInfoData struct {
	Handed string `json:"handed,omitempty"`
	Club   string `json:"club,omitempty"`
}

// ConnData is the typed payload for KindConnOpen/KindConnClose.
type ConnData struct {
	Reason string `json:"reason,omitempty"`
}

// HeartbeatGapData is the typed payload for KindHeartbeatGap.
type HeartbeatGapData struct {
	SilenceSeconds float64 `json:"silence_seconds"`
}

// NewID returns a new ULID string.
func NewID() string { return ulid.Make().String() }

// New builds an envelope with a fresh ID, the current time, and the given
// typed payload (marshalled into Data).
func New(kind Kind, seq uint64, deviceID, connID string, data any, raw json.RawMessage) (Envelope, error) {
	var d json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Envelope{}, err
		}
		d = b
	}
	return Envelope{
		ID:       NewID(),
		V:        EnvelopeVersion,
		Kind:     kind,
		ClientTS: time.Now(),
		Seq:      seq,
		DeviceID: deviceID,
		ConnID:   connID,
		Data:     d,
		Raw:      raw,
	}, nil
}

// Batch is the request body for POST /api/v1/events.
type Batch struct {
	BatchID string     `json:"batch_id"`
	SentAt  time.Time  `json:"sent_at"`
	Events  []Envelope `json:"events"`
}

// BatchResponse is the server's reply to an ingested batch.
type BatchResponse struct {
	Accepted   int `json:"accepted"`
	Duplicates int `json:"duplicates"`
}
