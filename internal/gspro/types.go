// Package gspro implements the GSPro Open Connect v1 wire protocol:
// the JSON message shapes exchanged between a launch monitor and GSPro
// Connect, and a resilient streaming decoder for reading them off a TCP
// stream. See https://gsprogolf.com/GSProConnectV1.html.
package gspro

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// Flex is a float64 that tolerates JSON numbers arriving as strings
// (some launch-monitor connectors quote their numerics). Empty strings
// and null decode to 0.
type Flex float64

func (f *Flex) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return err
		}
		*f = Flex(v)
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = Flex(v)
	return nil
}

// BallData is the measured ball flight in a launch monitor → GSPro message.
type BallData struct {
	Speed         Flex `json:"Speed"`
	SpinAxis      Flex `json:"SpinAxis"`
	TotalSpin     Flex `json:"TotalSpin"`
	BackSpin      Flex `json:"BackSpin"`
	SideSpin      Flex `json:"SideSpin"`
	HLA           Flex `json:"HLA"`
	VLA           Flex `json:"VLA"`
	CarryDistance Flex `json:"CarryDistance"`
}

// ClubData is the measured club delivery in a launch monitor → GSPro message.
type ClubData struct {
	Speed                Flex `json:"Speed"`
	AngleOfAttack        Flex `json:"AngleOfAttack"`
	FaceToTarget         Flex `json:"FaceToTarget"`
	Lie                  Flex `json:"Lie"`
	Loft                 Flex `json:"Loft"`
	Path                 Flex `json:"Path"`
	SpeedAtImpact        Flex `json:"SpeedAtImpact"`
	VerticalFaceImpact   Flex `json:"VerticalFaceImpact"`
	HorizontalFaceImpact Flex `json:"HorizontalFaceImpact"`
	ClosureRate          Flex `json:"ClosureRate"`
}

// ShotDataOptions describes what an LMMessage carries.
type ShotDataOptions struct {
	ContainsBallData          bool  `json:"ContainsBallData"`
	ContainsClubData          bool  `json:"ContainsClubData"`
	LaunchMonitorIsReady      *bool `json:"LaunchMonitorIsReady,omitempty"`
	LaunchMonitorBallDetected *bool `json:"LaunchMonitorBallDetected,omitempty"`
	IsHeartBeat               *bool `json:"IsHeartBeat,omitempty"`
}

// LMMessage is a launch monitor → GSPro message.
type LMMessage struct {
	DeviceID        string          `json:"DeviceID"`
	Units           string          `json:"Units,omitempty"`
	ShotNumber      int             `json:"ShotNumber"`
	APIVersion      string          `json:"APIversion"`
	BallData        *BallData       `json:"BallData,omitempty"`
	ClubData        *ClubData       `json:"ClubData,omitempty"`
	ShotDataOptions ShotDataOptions `json:"ShotDataOptions"`
}

// IsHeartbeat reports whether the message is a keepalive rather than a shot.
func (m *LMMessage) IsHeartbeat() bool {
	return m.ShotDataOptions.IsHeartBeat != nil && *m.ShotDataOptions.IsHeartBeat
}

// IsShot reports whether the message carries ball data for a real shot.
func (m *LMMessage) IsShot() bool {
	return m.ShotDataOptions.ContainsBallData && !m.IsHeartbeat()
}

// Player is the player context GSPro attaches to Code-201 responses.
type Player struct {
	Handed string `json:"Handed"`
	Club   string `json:"Club"`
}

// Response is a GSPro → launch monitor message.
// Code 200 acks a shot, 201 carries player info, 5xx signals failure.
type Response struct {
	Code    int     `json:"Code"`
	Message string  `json:"Message"`
	Player  *Player `json:"Player,omitempty"`
}

// ParseLMMessage best-effort decodes a launch monitor → GSPro JSON value.
func ParseLMMessage(raw json.RawMessage) (*LMMessage, error) {
	var m LMMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ParseResponse best-effort decodes a GSPro → launch monitor JSON value.
func ParseResponse(raw json.RawMessage) (*Response, error) {
	var r Response
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
