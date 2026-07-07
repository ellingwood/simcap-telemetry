package replaytool

import (
	"encoding/json"
	"math/rand"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
	"github.com/austinellingwood/simcap-telemetry/internal/gspro"
)

// clubProfile approximates a decent amateur's numbers per club.
type clubProfile struct {
	club      string
	ballSpeed [2]float64 // mph range
	vla       [2]float64
	spin      [2]float64
	carry     [2]float64
}

var profiles = map[string]clubProfile{
	"DR": {"DR", [2]float64{142, 155}, [2]float64{10, 14}, [2]float64{2100, 2900}, [2]float64{220, 252}},
	"3W": {"3W", [2]float64{132, 142}, [2]float64{11, 15}, [2]float64{3000, 3800}, [2]float64{200, 222}},
	"5I": {"5I", [2]float64{110, 120}, [2]float64{14, 18}, [2]float64{4500, 5500}, [2]float64{168, 185}},
	"7I": {"7I", [2]float64{98, 108}, [2]float64{16, 20}, [2]float64{6000, 7200}, [2]float64{145, 165}},
	"9I": {"9I", [2]float64{88, 96}, [2]float64{19, 24}, [2]float64{7500, 8800}, [2]float64{120, 138}},
	"PW": {"PW", [2]float64{80, 90}, [2]float64{22, 27}, [2]float64{8500, 9800}, [2]float64{100, 118}},
	"SW": {"SW", [2]float64{55, 78}, [2]float64{24, 32}, [2]float64{8800, 10500}, [2]float64{35, 90}},
}

type synth struct {
	rng *rand.Rand
	t   time.Time
	seq uint64
}

func newSynth(start time.Time) *synth {
	return &synth{rng: rand.New(rand.NewSource(start.UnixNano())), t: start}
}

func (s *synth) between(r [2]float64) float64 {
	return r[0] + s.rng.Float64()*(r[1]-r[0])
}

func (s *synth) ball(p clubProfile) *gspro.BallData {
	return &gspro.BallData{
		Speed:         gspro.Flex(s.between(p.ballSpeed)),
		SpinAxis:      gspro.Flex(s.between([2]float64{-8, 8})),
		TotalSpin:     gspro.Flex(s.between(p.spin)),
		HLA:           gspro.Flex(s.between([2]float64{-4, 4})),
		VLA:           gspro.Flex(s.between(p.vla)),
		CarryDistance: gspro.Flex(s.between(p.carry)),
	}
}

func (s *synth) clubData(p clubProfile) *gspro.ClubData {
	return &gspro.ClubData{
		Speed:         gspro.Flex(s.between(p.ballSpeed) / 1.45),
		AngleOfAttack: gspro.Flex(s.between([2]float64{-4, 3})),
		Path:          gspro.Flex(s.between([2]float64{-4, 4})),
		FaceToTarget:  gspro.Flex(s.between([2]float64{-3, 3})),
	}
}

// lmShot builds a wire LMMessage for RunLM's synthetic mode.
func (s *synth) lmShot(n int) gspro.LMMessage {
	keys := []string{"DR", "7I", "PW"}
	p := profiles[keys[s.rng.Intn(len(keys))]]
	return gspro.LMMessage{
		DeviceID:   "simcap-replay",
		Units:      "Yards",
		ShotNumber: n,
		APIVersion: "1",
		BallData:   s.ball(p),
		ClubData:   s.clubData(p),
		ShotDataOptions: gspro.ShotDataOptions{
			ContainsBallData: true,
			ContainsClubData: true,
		},
	}
}

func (s *synth) envelope(kind event.Kind, data any, at time.Time) event.Envelope {
	s.seq++
	b, _ := json.Marshal(data)
	return event.Envelope{
		ID:       ulid.MustNew(ulid.Timestamp(at), s.rng).String(),
		V:        event.EnvelopeVersion,
		Kind:     kind,
		ClientTS: at,
		Seq:      s.seq,
		DeviceID: "simcap-replay",
		ConnID:   "synthetic",
		Data:     b,
	}
}

// SyntheticRound generates the envelope stream a relay would have captured
// during a plausible round ending at end: per hole, a 201 club change and a
// shot per stroke (no putt shots — putts never reach a launch monitor,
// only PT club-change 201s).
func SyntheticRound(end time.Time, holes int) []event.Envelope {
	pars := []int{4, 4, 3, 5, 4, 4, 3, 4, 5, 4, 3, 4, 4, 5, 4, 3, 4, 5}
	s := newSynth(end)

	// Rough duration: walk backwards so the round ends near `end`.
	start := end.Add(-time.Duration(holes) * 12 * time.Minute)
	s.t = start

	var envs []event.Envelope
	shotNum := 0
	emitClub := func(club string) {
		envs = append(envs, s.envelope(event.KindPlayerInfo,
			event.PlayerInfoData{Handed: "RH", Club: club}, s.t))
	}
	emitShot := func(club string) {
		shotNum++
		p := profiles[club]
		envs = append(envs, s.envelope(event.KindShot, event.ShotData{
			ShotNumber: shotNum,
			Units:      "Yards",
			Ball:       s.ball(p),
			Club:       s.clubData(p),
			GSProClub:  club,
			Handed:     "RH",
		}, s.t))
		s.t = s.t.Add(time.Duration(30+s.rng.Intn(45)) * time.Second)
	}

	for h := 0; h < holes; h++ {
		par := pars[h%len(pars)]
		switch par {
		case 3:
			c := []string{"5I", "7I", "9I"}[s.rng.Intn(3)]
			emitClub(c)
			emitShot(c)
		case 4:
			emitClub("DR")
			emitShot("DR")
			c := []string{"7I", "9I", "PW"}[s.rng.Intn(3)]
			emitClub(c)
			emitShot(c)
		case 5:
			emitClub("DR")
			emitShot("DR")
			emitClub("3W")
			emitShot("3W")
			emitClub("PW")
			emitShot("PW")
		}
		if s.rng.Float64() < 0.3 { // missed green: chip
			emitClub("SW")
			emitShot("SW")
		}
		emitClub("PT") // putting happens on screen; no shot data
		s.t = s.t.Add(time.Duration(90+s.rng.Intn(120)) * time.Second)
	}
	return envs
}
