// Package store persists telemetry in SQLite (pure-Go driver). The events
// table is the immutable source of truth; shots/player_info/sessions are
// typed projections built at ingest time and rebuildable from it.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	_ "modernc.org/sqlite"

	"github.com/austinellingwood/simcap-telemetry/internal/event"
)

// timeFmt is fixed-width RFC3339 UTC so lexicographic string comparison in
// SQL matches chronological order (RFC3339Nano trims zeros and breaks this).
const timeFmt = "2006-01-02T15:04:05.000000000Z"

func fmtTime(t time.Time) string   { return t.UTC().Format(timeFmt) }
func parseTime(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }

type Store struct {
	db         *sql.DB
	sessionGap time.Duration
}

func Open(path string, sessionGap time.Duration) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// A single connection sidesteps SQLite writer contention entirely;
	// one household of golfers will never notice.
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, sessionGap: sessionGap}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for read-only dashboard queries.
func (s *Store) DB() *sql.DB { return s.db }

// IngestBatch idempotently stores a batch: duplicate event IDs are counted
// and skipped, new shot/player-info events are projected into their typed
// tables and assigned to sessions. One transaction per batch.
func (s *Store) IngestBatch(ctx context.Context, batch event.Batch) (accepted, duplicates int, err error) {
	now := time.Now()
	events := make([]event.Envelope, len(batch.Events))
	copy(events, batch.Events)
	// Client order: seq is monotonic per relay process; ULIDs break ties
	// across restarts.
	sort.Slice(events, func(i, j int) bool {
		if events[i].ClientTS.Equal(events[j].ClientTS) {
			return events[i].Seq < events[j].Seq
		}
		return events[i].ClientTS.Before(events[j].ClientTS)
	})

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	for _, e := range events {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO events
			(event_id, kind, envelope_v, client_ts, received_at, seq, source, device_id, conn_id, data, raw)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.ID, string(e.Kind), e.V, fmtTime(e.ClientTS), fmtTime(now),
			e.Seq, nullStr(e.Source), nullStr(e.DeviceID), nullStr(e.ConnID),
			nullRaw(e.Data), nullRaw(e.Raw))
		if err != nil {
			return 0, 0, fmt.Errorf("insert event %s: %w", e.ID, err)
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			duplicates++
			continue
		}
		accepted++
		switch e.Kind {
		case event.KindShot:
			if err := s.projectShot(ctx, tx, e); err != nil {
				return 0, 0, fmt.Errorf("project shot %s: %w", e.ID, err)
			}
		case event.KindPlayerInfo:
			if err := s.projectPlayerInfo(ctx, tx, e); err != nil {
				return 0, 0, fmt.Errorf("project player_info %s: %w", e.ID, err)
			}
		}
	}

	if batch.BatchID != "" {
		skew := now.Sub(batch.SentAt).Milliseconds()
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO batches
			(batch_id, sent_at, received_at, skew_ms, events, duplicates)
			VALUES (?, ?, ?, ?, ?, ?)`,
			batch.BatchID, fmtTime(batch.SentAt), fmtTime(now), skew, len(events), duplicates); err != nil {
			return 0, 0, err
		}
	}
	return accepted, duplicates, tx.Commit()
}

func (s *Store) projectShot(ctx context.Context, tx *sql.Tx, e event.Envelope) error {
	var d event.ShotData
	if len(e.Data) > 0 {
		if err := json.Unmarshal(e.Data, &d); err != nil {
			// Unparseable typed data is not fatal: the raw event is
			// stored; the projection just gets NULL telemetry.
			d = event.ShotData{}
		}
	}
	sessionID, err := s.ensureSession(ctx, tx, e.ClientTS, true)
	if err != nil {
		return err
	}
	club, handed := d.GSProClub, d.Handed
	if club == "" {
		// Fallback: relay may have restarted mid-round and lost its
		// player context; the 201 timeline has it.
		row := tx.QueryRowContext(ctx, `SELECT club, handed FROM player_info_events
			WHERE at <= ? ORDER BY at DESC LIMIT 1`, fmtTime(e.ClientTS))
		var c, h sql.NullString
		if err := row.Scan(&c, &h); err == nil {
			club, handed = c.String, h.String
		}
	}

	var b *event.ShotData = &d
	_, err = tx.ExecContext(ctx, `INSERT INTO shots
		(event_id, session_id, hit_at, shot_number, source, device_id, units,
		 ball_speed, spin_axis, total_spin, back_spin, side_spin, hla, vla, carry_distance,
		 club_speed, angle_of_attack, face_to_target, lie, loft, path,
		 speed_at_impact, vertical_face_impact, horizontal_face_impact, closure_rate,
		 gspro_club, handed, club_norm)
		VALUES (?,?,?,?,?,?,?, ?,?,?,?,?,?,?,?, ?,?,?,?,?,?, ?,?,?,?, ?,?,?)`,
		e.ID, sessionID, fmtTime(e.ClientTS), d.ShotNumber, nullStr(e.Source), nullStr(e.DeviceID), nullStr(d.Units),
		ballField(b, 0), ballField(b, 1), ballField(b, 2), ballField(b, 3),
		ballField(b, 4), ballField(b, 5), ballField(b, 6), ballField(b, 7),
		clubField(b, 0), clubField(b, 1), clubField(b, 2), clubField(b, 3),
		clubField(b, 4), clubField(b, 5), clubField(b, 6), clubField(b, 7),
		clubField(b, 8), clubField(b, 9),
		nullStr(club), nullStr(handed), nullStr(club))
	return err
}

func (s *Store) projectPlayerInfo(ctx context.Context, tx *sql.Tx, e event.Envelope) error {
	var d event.PlayerInfoData
	if len(e.Data) > 0 {
		_ = json.Unmarshal(e.Data, &d)
	}
	// Player-info events attach to a session but never open one: GSPro
	// re-sends context on connect, which shouldn't look like play.
	sessionID, err := s.ensureSession(ctx, tx, e.ClientTS, false)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO player_info_events
		(event_id, session_id, at, handed, club) VALUES (?,?,?,?,?)`,
		e.ID, nullStr(sessionID), fmtTime(e.ClientTS), nullStr(d.Handed), nullStr(d.Club))
	return err
}

// ensureSession finds the session covering t (within the idle gap on
// either side, so late redeliveries and historical imports both land in
// the right place) or, when create is set, opens a new one.
func (s *Store) ensureSession(ctx context.Context, tx *sql.Tx, t time.Time, create bool) (string, error) {
	lo := fmtTime(t.Add(-s.sessionGap))
	hi := fmtTime(t.Add(s.sessionGap))
	ts := fmtTime(t)

	var id, startedAt, lastEventAt string
	var endedAt sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT id, started_at, last_event_at, ended_at FROM sessions
		WHERE last_event_at >= ? AND started_at <= ?
		ORDER BY last_event_at DESC LIMIT 1`, lo, hi).
		Scan(&id, &startedAt, &lastEventAt, &endedAt)
	switch {
	case err == sql.ErrNoRows:
		if !create {
			return "", nil
		}
		id = event.NewID()
		_, err := tx.ExecContext(ctx, `INSERT INTO sessions
			(id, started_at, last_event_at, shot_count) VALUES (?, ?, ?, 1)`,
			id, ts, ts)
		return id, err
	case err != nil:
		return "", err
	}

	shotInc := 0
	if create {
		shotInc = 1
	}
	newStart := min(startedAt, ts)
	newLast := max(lastEventAt, ts)
	// A closed session extended by a late event stays closed, but its
	// end moves with the newest evidence.
	if endedAt.Valid && endedAt.String < newLast {
		endedAt.String = newLast
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions
		SET started_at = ?, last_event_at = ?, ended_at = ?, shot_count = shot_count + ?
		WHERE id = ?`, newStart, newLast, endedAt, shotInc, id)
	return id, err
}

// CloseIdleSessions marks sessions idle for longer than the gap as ended.
func (s *Store) CloseIdleSessions(ctx context.Context) error {
	cutoff := fmtTime(time.Now().Add(-s.sessionGap))
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET ended_at = last_event_at
		WHERE ended_at IS NULL AND last_event_at < ?`, cutoff)
	return err
}

// Stats for /statusz.
type Stats struct {
	Events     int64  `json:"events"`
	Shots      int64  `json:"shots"`
	Sessions   int64  `json:"sessions"`
	Rounds     int64  `json:"rounds"`
	LastIngest string `json:"last_ingest,omitempty"`
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	row := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM events),
		(SELECT COUNT(*) FROM shots),
		(SELECT COUNT(*) FROM sessions),
		(SELECT COUNT(*) FROM rounds),
		COALESCE((SELECT MAX(received_at) FROM events), '')`)
	err := row.Scan(&st.Events, &st.Shots, &st.Sessions, &st.Rounds, &st.LastIngest)
	return st, err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullRaw(r json.RawMessage) any {
	if len(r) == 0 {
		return nil
	}
	return string(r)
}

// ballField/clubField return the i-th telemetry column or NULL when the
// launch monitor sent no ball/club block.
func ballField(d *event.ShotData, i int) any {
	if d == nil || d.Ball == nil {
		return nil
	}
	b := d.Ball
	v := []float64{
		float64(b.Speed), float64(b.SpinAxis), float64(b.TotalSpin), float64(b.BackSpin),
		float64(b.SideSpin), float64(b.HLA), float64(b.VLA), float64(b.CarryDistance),
	}[i]
	return v
}

func clubField(d *event.ShotData, i int) any {
	if d == nil || d.Club == nil {
		return nil
	}
	c := d.Club
	v := []float64{
		float64(c.Speed), float64(c.AngleOfAttack), float64(c.FaceToTarget), float64(c.Lie),
		float64(c.Loft), float64(c.Path), float64(c.SpeedAtImpact), float64(c.VerticalFaceImpact),
		float64(c.HorizontalFaceImpact), float64(c.ClosureRate),
	}[i]
	return v
}
