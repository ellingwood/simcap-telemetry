package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
)

// PlayerInfo is one Code-201 event (club changes are hole-boundary hints).
type PlayerInfo struct {
	At     time.Time
	Club   string
	Handed string
}

// SessionPlayerInfos returns a session's 201 timeline in order.
func (s *Store) SessionPlayerInfos(ctx context.Context, sessionID string) ([]PlayerInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, COALESCE(club,''), COALESCE(handed,'')
		FROM player_info_events WHERE session_id = ? ORDER BY at`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlayerInfo
	for rows.Next() {
		var at string
		var pi PlayerInfo
		if err := rows.Scan(&at, &pi.Club, &pi.Handed); err != nil {
			return nil, err
		}
		pi.At = parseTime(at)
		out = append(out, pi)
	}
	return out, rows.Err()
}

// Round mirrors the simhandicap-v2 rounds row (see 001_init.sql) so the
// future exporter is a serializer, not a schema change.
type Round struct {
	ID        string
	SessionID string
	Status    string // draft|confirmed|exported
	PlayedAt  time.Time
	CreatedAt time.Time

	CourseID     string
	CourseName   string
	TeeName      string
	CourseRating float64
	Slope        float64
	PuttingMode  string
	PinPlacement string
	Wind         string
	Mulligans    string

	HolesPlayed int
	GrossScore  int
}

// RoundHole is one hole with its assigned shots.
type RoundHole struct {
	Number int
	Par    int
	Score  int
	Putts  int
	Shots  []RoundShot
}

// RoundShot is a shot in the context of a round assignment.
type RoundShot struct {
	Shot
	StrokeNo   int
	IsMulligan bool
}

// StrokesFromShots counts non-mulligan launch-monitor shots on the hole.
func (h RoundHole) StrokesFromShots() int {
	n := 0
	for _, s := range h.Shots {
		if !s.IsMulligan {
			n++
		}
	}
	return n
}

// CreateRound creates a draft round over the given shot segmentation
// (ordered hole → ordered event IDs) with par guesses.
func (s *Store) CreateRound(ctx context.Context, sessionID string, playedAt time.Time, segments [][]string, parGuesses []int) (string, error) {
	if len(segments) == 0 {
		return "", fmt.Errorf("no shots to build a round from")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	id := NewRoundID()
	_, err = tx.ExecContext(ctx, `INSERT INTO rounds (id, session_id, status, played_at, holes_played, created_at)
		VALUES (?, ?, 'draft', ?, ?, ?)`, id, sessionID, fmtTime(playedAt), len(segments), fmtTime(time.Now()))
	if err != nil {
		return "", err
	}
	if err := insertSegments(ctx, tx, id, segments, parGuesses, nil, nil); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func insertSegments(ctx context.Context, tx *sql.Tx, roundID string, segments [][]string, pars []int, holeMeta map[int][3]sql.NullInt64, mulligans map[string]bool) error {
	for i, seg := range segments {
		hole := i + 1
		var par, score, putts any
		if pars != nil && i < len(pars) && pars[i] > 0 {
			par = pars[i]
		}
		if m, ok := holeMeta[hole]; ok {
			if m[0].Valid {
				par = m[0].Int64
			}
			if m[1].Valid {
				score = m[1].Int64
			}
			if m[2].Valid {
				putts = m[2].Int64
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO round_holes (round_id, hole_number, par, score, putts)
			VALUES (?, ?, ?, ?, ?)`, roundID, hole, par, score, putts); err != nil {
			return err
		}
		for j, eventID := range seg {
			if _, err := tx.ExecContext(ctx, `INSERT INTO round_shot_assignments
				(round_id, hole_number, event_id, stroke_no, is_mulligan) VALUES (?, ?, ?, ?, ?)`,
				roundID, hole, eventID, j+1, boolInt(mulligans[eventID])); err != nil {
				return err
			}
		}
	}
	return nil
}

// NewRoundID is a ULID (kept separate for readability at call sites).
func NewRoundID() string { return event.NewID() }

// GetRound returns a round, or nil.
func (s *Store) GetRound(ctx context.Context, id string) (*Round, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, COALESCE(session_id,''), status, played_at, created_at,
		COALESCE(course_id,''), COALESCE(course_name,''), COALESCE(tee_name,''),
		COALESCE(course_rating,0), COALESCE(slope,0),
		COALESCE(putting_mode,''), COALESCE(pin_placement,''), COALESCE(wind,''), COALESCE(mulligans,''),
		holes_played, COALESCE(gross_score,0)
		FROM rounds WHERE id = ?`, id)
	var r Round
	var played, created string
	err := row.Scan(&r.ID, &r.SessionID, &r.Status, &played, &created,
		&r.CourseID, &r.CourseName, &r.TeeName, &r.CourseRating, &r.Slope,
		&r.PuttingMode, &r.PinPlacement, &r.Wind, &r.Mulligans,
		&r.HolesPlayed, &r.GrossScore)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.PlayedAt, r.CreatedAt = parseTime(played), parseTime(created)
	return &r, nil
}

// Rounds lists all rounds, newest first.
func (s *Store) Rounds(ctx context.Context) ([]Round, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM rounds ORDER BY played_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Round
	for _, id := range ids {
		r, err := s.GetRound(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, nil
}

// RoundHoles returns a round's holes with their shots in stroke order.
func (s *Store) RoundHoles(ctx context.Context, roundID string) ([]RoundHole, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hole_number, COALESCE(par,0), COALESCE(score,0), COALESCE(putts,0)
		FROM round_holes WHERE round_id = ? ORDER BY hole_number`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var holes []RoundHole
	for rows.Next() {
		var h RoundHole
		if err := rows.Scan(&h.Number, &h.Par, &h.Score, &h.Putts); err != nil {
			return nil, err
		}
		holes = append(holes, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	srows, err := s.db.QueryContext(ctx, `SELECT `+shotCols+`, a.hole_number, a.stroke_no, a.is_mulligan
		FROM round_shot_assignments a JOIN shots s ON s.event_id = a.event_id
		WHERE a.round_id = ? ORDER BY a.hole_number, a.stroke_no`, roundID)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	byHole := map[int][]RoundShot{}
	for srows.Next() {
		var rs RoundShot
		var hitAt string
		var excluded, mull int
		var hole int
		var ballSpeed, totalSpin, spinAxis, hla, vla, carry, clubSpeed sql.NullFloat64
		if err := srows.Scan(&rs.EventID, &rs.SessionID, &hitAt, &rs.ShotNumber,
			&rs.Club, &rs.ShotType, &excluded,
			&ballSpeed, &totalSpin, &spinAxis, &hla, &vla, &carry, &clubSpeed,
			&hole, &rs.StrokeNo, &mull); err != nil {
			return nil, err
		}
		rs.HitAt = parseTime(hitAt)
		rs.Excluded = excluded != 0
		rs.IsMulligan = mull != 0
		rs.HasBall, rs.HasClub = ballSpeed.Valid, clubSpeed.Valid
		rs.BallSpeed, rs.TotalSpin, rs.SpinAxis = ballSpeed.Float64, totalSpin.Float64, spinAxis.Float64
		rs.HLA, rs.VLA, rs.Carry, rs.ClubSpeed = hla.Float64, vla.Float64, carry.Float64, clubSpeed.Float64
		byHole[hole] = append(byHole[hole], rs)
	}
	if err := srows.Err(); err != nil {
		return nil, err
	}
	for i := range holes {
		holes[i].Shots = byHole[holes[i].Number]
	}
	return holes, nil
}

// resegment rebuilds a draft round's holes from a new segmentation,
// preserving hole meta by position and per-shot mulligan flags.
func (s *Store) resegment(ctx context.Context, roundID string, segments [][]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	holeMeta := map[int][3]sql.NullInt64{}
	rows, err := tx.QueryContext(ctx, `SELECT hole_number, par, score, putts FROM round_holes WHERE round_id = ?`, roundID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n int
		var m [3]sql.NullInt64
		if err := rows.Scan(&n, &m[0], &m[1], &m[2]); err != nil {
			rows.Close()
			return err
		}
		holeMeta[n] = m
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	mulligans := map[string]bool{}
	mrows, err := tx.QueryContext(ctx, `SELECT event_id, is_mulligan FROM round_shot_assignments WHERE round_id = ?`, roundID)
	if err != nil {
		return err
	}
	for mrows.Next() {
		var id string
		var m int
		if err := mrows.Scan(&id, &m); err != nil {
			mrows.Close()
			return err
		}
		mulligans[id] = m != 0
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM round_shot_assignments WHERE round_id = ?`, roundID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM round_holes WHERE round_id = ?`, roundID); err != nil {
		return err
	}
	if err := insertSegments(ctx, tx, roundID, segments, nil, holeMeta, mulligans); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rounds SET holes_played = ? WHERE id = ?`, len(segments), roundID); err != nil {
		return err
	}
	return tx.Commit()
}

// currentSegments loads the round's hole → event-ID lists in order.
func (s *Store) currentSegments(ctx context.Context, roundID string) ([][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT hole_number, event_id FROM round_shot_assignments
		WHERE round_id = ? ORDER BY hole_number, stroke_no`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var segs [][]string
	last := -1
	for rows.Next() {
		var hole int
		var id string
		if err := rows.Scan(&hole, &id); err != nil {
			return nil, err
		}
		if hole != last {
			segs = append(segs, nil)
			last = hole
		}
		segs[len(segs)-1] = append(segs[len(segs)-1], id)
	}
	return segs, rows.Err()
}

// SplitHole starts a new hole at the given shot.
func (s *Store) SplitHole(ctx context.Context, roundID, eventID string) error {
	segs, err := s.currentSegments(ctx, roundID)
	if err != nil {
		return err
	}
	var out [][]string
	for _, seg := range segs {
		splitAt := -1
		for i, id := range seg {
			if id == eventID {
				splitAt = i
				break
			}
		}
		if splitAt <= 0 { // not found, or already first of its hole
			out = append(out, seg)
			continue
		}
		out = append(out, seg[:splitAt], seg[splitAt:])
	}
	return s.resegment(ctx, roundID, out)
}

// MergeHole merges the given hole into the previous one.
func (s *Store) MergeHole(ctx context.Context, roundID string, hole int) error {
	segs, err := s.currentSegments(ctx, roundID)
	if err != nil {
		return err
	}
	if hole <= 1 || hole > len(segs) {
		return fmt.Errorf("cannot merge hole %d", hole)
	}
	var out [][]string
	for i, seg := range segs {
		if i+1 == hole {
			out[len(out)-1] = append(out[len(out)-1], seg...)
			continue
		}
		out = append(out, seg)
	}
	return s.resegment(ctx, roundID, out)
}

// UpdateHole sets par/score/putts (0 clears the field).
func (s *Store) UpdateHole(ctx context.Context, roundID string, hole, par, score, putts int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE round_holes SET par = ?, score = ?, putts = ?
		WHERE round_id = ? AND hole_number = ?`,
		nullPos(par), nullPos(score), nullPos(putts), roundID, hole)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("hole %d not found", hole)
	}
	return nil
}

// SetMulligan flags/unflags one assigned shot as a mulligan.
func (s *Store) SetMulligan(ctx context.Context, roundID, eventID string, mulligan bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE round_shot_assignments SET is_mulligan = ?
		WHERE round_id = ? AND event_id = ?`, boolInt(mulligan), roundID, eventID)
	return err
}

// RoundMeta is the user-entered course/tee/settings metadata, matching
// simhandicap-v2's enums.
type RoundMeta struct {
	CourseID     string
	CourseName   string
	TeeName      string
	CourseRating float64
	Slope        float64
	PuttingMode  string
	PinPlacement string
	Wind         string
	Mulligans    string
}

// UpdateRoundMeta saves the metadata fields.
func (s *Store) UpdateRoundMeta(ctx context.Context, roundID string, m RoundMeta) error {
	_, err := s.db.ExecContext(ctx, `UPDATE rounds SET course_id=?, course_name=?, tee_name=?,
		course_rating=?, slope=?, putting_mode=?, pin_placement=?, wind=?, mulligans=?
		WHERE id = ?`,
		nullStr(m.CourseID), nullStr(m.CourseName), nullStr(m.TeeName),
		nullPosF(m.CourseRating), nullPosF(m.Slope),
		nullStr(m.PuttingMode), nullStr(m.PinPlacement), nullStr(m.Wind), nullStr(m.Mulligans),
		roundID)
	return err
}

// ConfirmRound validates every hole has a score, computes the gross, and
// marks the round confirmed.
func (s *Store) ConfirmRound(ctx context.Context, roundID string) error {
	holes, err := s.RoundHoles(ctx, roundID)
	if err != nil {
		return err
	}
	gross := 0
	for _, h := range holes {
		if h.Score <= 0 {
			return fmt.Errorf("hole %d has no score", h.Number)
		}
		gross += h.Score
	}
	_, err = s.db.ExecContext(ctx, `UPDATE rounds SET status='confirmed', gross_score=? WHERE id=?`, gross, roundID)
	return err
}

// DeleteRound removes a draft round (holes and assignments cascade).
func (s *Store) DeleteRound(ctx context.Context, roundID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM rounds WHERE id = ?`, roundID)
	return err
}

func nullPos(v int) any {
	if v <= 0 {
		return nil
	}
	return v
}

func nullPosF(v float64) any {
	if v <= 0 {
		return nil
	}
	return v
}
