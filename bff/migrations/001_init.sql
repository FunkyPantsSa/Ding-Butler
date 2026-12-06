-- Ding-Butler SQLite schema (WAL mode)
CREATE TABLE IF NOT EXISTS streams (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  mi_device_id TEXT DEFAULT '',
  internal_rtsp_url TEXT NOT NULL,
  analysis_resolution TEXT NOT NULL DEFAULT 'original',
  analysis_fps INTEGER NOT NULL DEFAULT 0,
  mode TEXT NOT NULL DEFAULT 'away',
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS calibrations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  preset_id INTEGER DEFAULT 0,
  resolution_w INTEGER NOT NULL,
  resolution_h INTEGER NOT NULL,
  polygons_json TEXT NOT NULL,
  snapshot_ref TEXT DEFAULT '',
  created_at INTEGER NOT NULL,
  UNIQUE(stream_id, version)
);

CREATE TABLE IF NOT EXISTS detection_events (
  event_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  stream_id TEXT NOT NULL,
  type TEXT NOT NULL,
  confidence REAL NOT NULL,
  bbox_json TEXT DEFAULT '',
  track_id TEXT DEFAULT '',
  pts INTEGER NOT NULL,
  wall_time_ms INTEGER NOT NULL,
  calibration_version INTEGER NOT NULL,
  model_version TEXT DEFAULT '',
  payload_json TEXT DEFAULT '{}',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_det_stream_time ON detection_events(stream_id, wall_time_ms);
CREATE INDEX IF NOT EXISTS idx_det_time ON detection_events(wall_time_ms, event_id);

CREATE TABLE IF NOT EXISTS business_events (
  id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL,
  event_type TEXT NOT NULL,
  severity TEXT NOT NULL,
  rule_id TEXT DEFAULT '',
  rule_name TEXT DEFAULT '',
  rule_version INTEGER DEFAULT 0,
  trigger_evidence_json TEXT DEFAULT '{}',
  dedup_key TEXT NOT NULL,
  detection_event_ids_json TEXT NOT NULL,
  summary TEXT DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open',
  occurred_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_be_dedup ON business_events(dedup_key);
CREATE INDEX IF NOT EXISTS idx_be_stream_time ON business_events(stream_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_be_time_id ON business_events(occurred_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS media_refs (
  ref_id TEXT PRIMARY KEY,
  business_event_id TEXT DEFAULT '',
  stream_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  path TEXT NOT NULL,
  start_pts INTEGER DEFAULT 0,
  end_pts INTEGER DEFAULT 0,
  -- Unlike legacy PTS estimates, these identify the actual exported interval.
  start_wall_ms INTEGER,
  end_wall_ms INTEGER,
  expires_at INTEGER DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_media_refs_be ON media_refs(business_event_id);
CREATE INDEX IF NOT EXISTS idx_media_refs_path ON media_refs(path);

-- Durable event clip work survives process restarts and is independent of
-- detection ingestion and notification delivery.
CREATE TABLE IF NOT EXISTS event_clip_jobs (
  business_event_id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL,
  occurred_at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER NOT NULL,
  last_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_clip_jobs_due ON event_clip_jobs(status, next_attempt_at);

CREATE TABLE IF NOT EXISTS segments (
  segment_id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL,
  path TEXT NOT NULL,
  start_pts INTEGER NOT NULL,
  end_pts INTEGER NOT NULL,
  start_wall_ms INTEGER NOT NULL,
  end_wall_ms INTEGER NOT NULL,
  codec TEXT DEFAULT 'h264',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_seg_stream_time ON segments(stream_id, start_pts);

CREATE TABLE IF NOT EXISTS notification_outbox (
  id TEXT PRIMARY KEY,
  business_event_id TEXT NOT NULL,
  channel TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER DEFAULT 0,
  last_error TEXT DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_outbox_status ON notification_outbox(status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_outbox_time ON notification_outbox(created_at, id);

CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

-- The singleton administrator credential is stored as a password hash.
-- The credential row is never exposed through the database browser.
CREATE TABLE IF NOT EXISTS admin_credentials (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  username TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  must_change_password INTEGER NOT NULL DEFAULT 1,
  version INTEGER NOT NULL DEFAULT 1,
  updated_at INTEGER NOT NULL
);

-- Only token hashes are stored; sessions are never exposed in the database browser.
CREATE TABLE IF NOT EXISTS auth_sessions (
  token_hash TEXT PRIMARY KEY,
  family_hash TEXT NOT NULL,
  active INTEGER NOT NULL DEFAULT 1,
  username TEXT NOT NULL,
  credential_version INTEGER NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_expiry ON auth_sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_auth_sessions_family ON auth_sessions(family_hash);

CREATE TABLE IF NOT EXISTS model_versions (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  path TEXT NOT NULL,
  loaded_by TEXT DEFAULT '',
  created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS false_positive_feedback (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_id TEXT NOT NULL,
  event_type TEXT NOT NULL,
  cell TEXT NOT NULL,
  business_event_id TEXT DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_fp_lookup ON false_positive_feedback(stream_id, event_type, cell, created_at);

CREATE TABLE IF NOT EXISTS stream_presets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  stream_id TEXT NOT NULL,
  preset_id INTEGER NOT NULL,
  name TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  UNIQUE(stream_id, preset_id)
);


