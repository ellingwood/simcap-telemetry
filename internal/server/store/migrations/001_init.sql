-- Immutable ingest log: every envelope the relay ever shipped, verbatim.
-- Typed tables below are projections and can be rebuilt from this.
CREATE TABLE events (
  event_id    TEXT PRIMARY KEY,          -- client ULID (idempotency key)
  kind        TEXT NOT NULL,
  envelope_v  INTEGER NOT NULL,
  client_ts   TEXT NOT NULL,             -- RFC3339, relay clock
  received_at TEXT NOT NULL,             -- RFC3339, server clock
  seq         INTEGER,
  device_id   TEXT,
  conn_id     TEXT,
  data        TEXT,                      -- typed payload JSON
  raw         TEXT                       -- verbatim wire JSON (when applicable)
);
CREATE INDEX events_client_ts ON events(client_ts);

-- Ingest bookkeeping (clock skew per batch is measured, not assumed).
CREATE TABLE batches (
  batch_id    TEXT PRIMARY KEY,
  sent_at     TEXT NOT NULL,
  received_at TEXT NOT NULL,
  skew_ms     INTEGER NOT NULL,
  events      INTEGER NOT NULL,
  duplicates  INTEGER NOT NULL
);

-- A session is a continuous period of play, auto-opened on activity and
-- closed after a configurable idle gap.
CREATE TABLE sessions (
  id            TEXT PRIMARY KEY,        -- ULID
  started_at    TEXT NOT NULL,
  ended_at      TEXT,                    -- NULL = open
  last_event_at TEXT NOT NULL,
  shot_count    INTEGER NOT NULL DEFAULT 0,
  note          TEXT
);

-- Typed projection of shot events.
CREATE TABLE shots (
  event_id    TEXT PRIMARY KEY REFERENCES events(event_id),
  session_id  TEXT NOT NULL REFERENCES sessions(id),
  hit_at      TEXT NOT NULL,
  shot_number INTEGER,
  device_id   TEXT,
  units       TEXT,
  -- BallData (NULL when the launch monitor sent none)
  ball_speed REAL, spin_axis REAL, total_spin REAL, back_spin REAL,
  side_spin REAL, hla REAL, vla REAL, carry_distance REAL,
  -- ClubData (NULL when the launch monitor sent none)
  club_speed REAL, angle_of_attack REAL, face_to_target REAL, lie REAL,
  loft REAL, path REAL, speed_at_impact REAL, vertical_face_impact REAL,
  horizontal_face_impact REAL, closure_rate REAL,
  -- Player context from the most recent Code-201 before this shot
  gspro_club  TEXT,
  handed      TEXT,
  -- User curation
  club_norm   TEXT,                      -- normalized club, defaults from gspro_club
  shot_type   TEXT,                      -- tee|approach|chip|pitch|bunker|putt|other
  tags        TEXT,                      -- JSON array
  excluded    INTEGER NOT NULL DEFAULT 0 -- mishit/warmup: hidden from stats
);
CREATE INDEX shots_session ON shots(session_id, hit_at);
CREATE INDEX shots_club ON shots(club_norm, hit_at);

-- Code-201 player-info timeline (club changes are hole-boundary hints).
CREATE TABLE player_info_events (
  event_id   TEXT PRIMARY KEY REFERENCES events(event_id),
  session_id TEXT REFERENCES sessions(id),
  at         TEXT NOT NULL,
  handed     TEXT,
  club       TEXT
);
CREATE INDEX player_info_at ON player_info_events(at);

-- Rounds: field names deliberately mirror simhandicap-v2's rounds table so
-- a future exporter is a serializer, not a schema change.
CREATE TABLE rounds (
  id            TEXT PRIMARY KEY,
  session_id    TEXT REFERENCES sessions(id),
  status        TEXT NOT NULL DEFAULT 'draft',  -- draft|confirmed|exported
  played_at     TEXT NOT NULL,
  course_id     TEXT,                           -- simhandicap-v2 course slug
  course_name   TEXT,
  tee_name      TEXT,
  course_rating REAL,
  slope         REAL,
  putting_mode  TEXT,                           -- auto_2putt|gimme_5|putt_all
  pin_placement TEXT,                           -- thu|fri|sat|sun
  wind          TEXT,                           -- off|light|strong
  mulligans     TEXT,                           -- on|off
  holes_played  INTEGER NOT NULL DEFAULT 18,
  gross_score   INTEGER,
  exported_at   TEXT,
  export_ref    TEXT,
  created_at    TEXT NOT NULL
);

CREATE TABLE round_holes (
  round_id    TEXT NOT NULL REFERENCES rounds(id) ON DELETE CASCADE,
  hole_number INTEGER NOT NULL,                 -- 1..18
  par         INTEGER,
  score       INTEGER,                          -- gross, user-confirmed
  putts       INTEGER,                          -- manual; putts never reach the LM
  PRIMARY KEY (round_id, hole_number)
);

CREATE TABLE round_shot_assignments (
  round_id    TEXT NOT NULL,
  hole_number INTEGER NOT NULL,
  event_id    TEXT NOT NULL REFERENCES shots(event_id),
  stroke_no   INTEGER,
  is_mulligan INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (round_id, event_id),
  FOREIGN KEY (round_id, hole_number) REFERENCES round_holes(round_id, hole_number) ON DELETE CASCADE
);
