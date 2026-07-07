package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Shot is the dashboard's view of one shot.
type Shot struct {
	EventID    string
	SessionID  string
	HitAt      time.Time
	ShotNumber int
	Club       string // club_norm, falling back to gspro_club
	ShotType   string
	Excluded   bool

	BallSpeed float64
	TotalSpin float64
	SpinAxis  float64
	HLA       float64
	VLA       float64
	Carry     float64
	ClubSpeed float64

	HasBall bool
	HasClub bool
}

const shotCols = `s.event_id, s.session_id, s.hit_at, COALESCE(s.shot_number,0),
	COALESCE(s.club_norm, s.gspro_club, ''), COALESCE(s.shot_type,''), s.excluded,
	s.ball_speed, s.total_spin, s.spin_axis, s.hla, s.vla, s.carry_distance, s.club_speed`

func scanShot(rows interface{ Scan(...any) error }) (Shot, error) {
	var sh Shot
	var hitAt string
	var excluded int
	var ballSpeed, totalSpin, spinAxis, hla, vla, carry, clubSpeed sql.NullFloat64
	err := rows.Scan(&sh.EventID, &sh.SessionID, &hitAt, &sh.ShotNumber,
		&sh.Club, &sh.ShotType, &excluded,
		&ballSpeed, &totalSpin, &spinAxis, &hla, &vla, &carry, &clubSpeed)
	if err != nil {
		return sh, err
	}
	sh.HitAt = parseTime(hitAt)
	sh.Excluded = excluded != 0
	sh.HasBall = ballSpeed.Valid
	sh.HasClub = clubSpeed.Valid
	sh.BallSpeed, sh.TotalSpin, sh.SpinAxis = ballSpeed.Float64, totalSpin.Float64, spinAxis.Float64
	sh.HLA, sh.VLA, sh.Carry, sh.ClubSpeed = hla.Float64, vla.Float64, carry.Float64, clubSpeed.Float64
	return sh, nil
}

// Session is the dashboard's view of one session.
type Session struct {
	ID        string
	StartedAt time.Time
	EndedAt   time.Time // zero when open
	Open      bool
	ShotCount int
	Note      string
	Clubs     string // comma-joined distinct clubs, for the list view
}

func (s Session) Duration() time.Duration {
	end := s.EndedAt
	if s.Open {
		end = time.Now()
	}
	return end.Sub(s.StartedAt).Round(time.Minute)
}

// OpenSession returns the most recent open session, or nil.
func (s *Store) OpenSession(ctx context.Context) (*Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, started_at, COALESCE(ended_at,''), shot_count, COALESCE(note,'')
		FROM sessions WHERE ended_at IS NULL ORDER BY last_event_at DESC LIMIT 1`)
	sess, err := scanSession(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func scanSession(row interface{ Scan(...any) error }) (Session, error) {
	var sess Session
	var started, ended, note string
	if err := row.Scan(&sess.ID, &started, &ended, &sess.ShotCount, &note); err != nil {
		return sess, err
	}
	sess.StartedAt = parseTime(started)
	sess.Note = note
	if ended == "" {
		sess.Open = true
	} else {
		sess.EndedAt = parseTime(ended)
	}
	return sess, nil
}

// Sessions lists all sessions, newest first, with the clubs seen in each.
func (s *Store) Sessions(ctx context.Context) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, started_at, COALESCE(ended_at,''), shot_count, COALESCE(note,'')
		FROM sessions ORDER BY started_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		clubs, err := s.sessionClubs(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Clubs = strings.Join(clubs, ", ")
	}
	return out, nil
}

func (s *Store) sessionClubs(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT COALESCE(club_norm, gspro_club, '')
		FROM shots WHERE session_id = ?`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clubs []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		if c != "" {
			clubs = append(clubs, c)
		}
	}
	sortClubs(clubs)
	return clubs, rows.Err()
}

// Session returns one session by ID, or nil.
func (s *Store) Session(ctx context.Context, id string) (*Session, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, started_at, COALESCE(ended_at,''), shot_count, COALESCE(note,'')
		FROM sessions WHERE id = ?`, id)
	sess, err := scanSession(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// SessionShots returns a session's shots in play order.
func (s *Store) SessionShots(ctx context.Context, sessionID string) ([]Shot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+shotCols+` FROM shots s
		WHERE s.session_id = ? ORDER BY s.hit_at`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectShots(rows)
}

// RecentShots returns the newest shots across all sessions.
func (s *Store) RecentShots(ctx context.Context, limit int) ([]Shot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+shotCols+` FROM shots s
		ORDER BY s.hit_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectShots(rows)
}

func collectShots(rows *sql.Rows) ([]Shot, error) {
	var out []Shot
	for rows.Next() {
		sh, err := scanShot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// UpdateShotCuration sets the user-editable fields on a shot.
func (s *Store) UpdateShotCuration(ctx context.Context, eventID, clubNorm, shotType string, excluded bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE shots
		SET club_norm = ?, shot_type = ?, excluded = ? WHERE event_id = ?`,
		nullStr(clubNorm), nullStr(shotType), boolInt(excluded), eventID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("shot %s not found", eventID)
	}
	return nil
}

// GetShot returns one shot by event ID, or nil.
func (s *Store) GetShot(ctx context.Context, eventID string) (*Shot, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+shotCols+` FROM shots s WHERE s.event_id = ?`, eventID)
	sh, err := scanShot(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sh, nil
}

// ClubStat aggregates one club's included shots.
type ClubStat struct {
	Club      string
	Count     int
	CarryAvg  float64
	CarryP25  float64
	CarryP50  float64
	CarryP75  float64
	BallSpeed float64 // avg
	TotalSpin float64 // avg
}

// ClubStats aggregates carries per club across all included shots that
// have ball data.
func (s *Store) ClubStats(ctx context.Context) ([]ClubStat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(club_norm, gspro_club, ''),
		carry_distance, ball_speed, COALESCE(total_spin, 0)
		FROM shots WHERE excluded = 0 AND carry_distance IS NOT NULL AND ball_speed IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type acc struct {
		carries []float64
		speed   float64
		spin    float64
	}
	byClub := map[string]*acc{}
	for rows.Next() {
		var club string
		var carry, speed, spin float64
		if err := rows.Scan(&club, &carry, &speed, &spin); err != nil {
			return nil, err
		}
		if club == "" {
			club = "?"
		}
		a := byClub[club]
		if a == nil {
			a = &acc{}
			byClub[club] = a
		}
		a.carries = append(a.carries, carry)
		a.speed += speed
		a.spin += spin
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []ClubStat
	for club, a := range byClub {
		n := len(a.carries)
		sort.Float64s(a.carries)
		out = append(out, ClubStat{
			Club:      club,
			Count:     n,
			CarryAvg:  mean(a.carries),
			CarryP25:  percentile(a.carries, 0.25),
			CarryP50:  percentile(a.carries, 0.50),
			CarryP75:  percentile(a.carries, 0.75),
			BallSpeed: a.speed / float64(n),
			TotalSpin: a.spin / float64(n),
		})
	}
	sort.Slice(out, func(i, j int) bool { return clubOrder(out[i].Club) < clubOrder(out[j].Club) })
	return out, nil
}

// TrendPoint is one session's median carry for a club.
type TrendPoint struct {
	SessionID string
	At        time.Time
	Median    float64
	Count     int
}

// ClubTrend returns per-session median carry for one club, oldest first.
func (s *Store) ClubTrend(ctx context.Context, club string) ([]TrendPoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.session_id, ss.started_at, s.carry_distance
		FROM shots s JOIN sessions ss ON ss.id = s.session_id
		WHERE s.excluded = 0 AND s.carry_distance IS NOT NULL
		  AND COALESCE(s.club_norm, s.gspro_club) = ?
		ORDER BY ss.started_at`, club)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TrendPoint
	var carries []float64
	flush := func() {
		if len(carries) == 0 {
			return
		}
		sort.Float64s(carries)
		out[len(out)-1].Median = percentile(carries, 0.5)
		out[len(out)-1].Count = len(carries)
		carries = nil
	}
	for rows.Next() {
		var sid, started string
		var carry float64
		if err := rows.Scan(&sid, &started, &carry); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].SessionID != sid {
			flush()
			out = append(out, TrendPoint{SessionID: sid, At: parseTime(started)})
		}
		carries = append(carries, carry)
	}
	flush()
	return out, rows.Err()
}

// AllClubs returns every club seen on included shots, in golf-bag order.
func (s *Store) AllClubs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT COALESCE(club_norm, gspro_club, '')
		FROM shots WHERE excluded = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clubs []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		if c != "" {
			clubs = append(clubs, c)
		}
	}
	sortClubs(clubs)
	return clubs, rows.Err()
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var sum float64
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

// percentile of a sorted slice, linear interpolation.
func percentile(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo := int(pos)
	if lo >= n-1 {
		return sorted[n-1]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[lo+1]*frac
}

// clubOrder ranks GSPro club codes in golf-bag order for stable display.
var clubRank = map[string]int{
	"DR": 0, "3W": 2, "4W": 3, "5W": 4, "7W": 5,
	"2H": 10, "3H": 11, "4H": 12, "5H": 13,
	"1I": 20, "2I": 21, "3I": 22, "4I": 23, "5I": 24, "6I": 25, "7I": 26, "8I": 27, "9I": 28,
	"PW": 30, "GW": 31, "AW": 31, "SW": 32, "LW": 33,
	"PT": 40,
}

func clubOrder(c string) int {
	if r, ok := clubRank[strings.ToUpper(c)]; ok {
		return r
	}
	return 35 // unknown codes between wedges and putter
}

func sortClubs(clubs []string) {
	sort.Slice(clubs, func(i, j int) bool {
		ri, rj := clubOrder(clubs[i]), clubOrder(clubs[j])
		if ri != rj {
			return ri < rj
		}
		return clubs[i] < clubs[j]
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
