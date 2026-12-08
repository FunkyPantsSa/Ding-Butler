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
CREATE TABLE IF NOT EXISTS media_archive_jobs (
  path TEXT PRIMARY KEY,
  next_attempt_at INTEGER NOT NULL DEFAULT 0,
  failures INTEGER NOT NULL DEFAULT 0,
  receipt TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_media_archive_jobs_due ON media_archive_jobs(next_attempt_at, path);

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



CREATE TABLE IF NOT EXISTS patrol_plans (
  stream_id TEXT PRIMARY KEY REFERENCES streams(id) ON DELETE CASCADE,
  revision INTEGER NOT NULL,
  device_key TEXT NOT NULL,
  enabled INTEGER NOT NULL,
  next_at INTEGER NOT NULL,
  config TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_patrol_plans_due ON patrol_plans(enabled, next_at);

CREATE TABLE IF NOT EXISTS patrol_runs (
  id TEXT PRIMARY KEY,
  stream_id TEXT NOT NULL REFERENCES streams(id) ON DELETE CASCADE,
  device_key TEXT NOT NULL,
  trigger_key TEXT NOT NULL,
  trigger_source TEXT NOT NULL,
  config TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL DEFAULT 0,
  phase TEXT NOT NULL,
  return_state TEXT NOT NULL DEFAULT 'pending',
  calibration_state TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  stop_requested INTEGER NOT NULL DEFAULT 0,
  current_ordinal INTEGER NOT NULL DEFAULT -1,
  epoch INTEGER NOT NULL DEFAULT 0,
  worker TEXT NOT NULL DEFAULT '',
  lease_until INTEGER NOT NULL DEFAULT 0,
  UNIQUE(stream_id, trigger_key)
);
CREATE INDEX IF NOT EXISTS idx_patrol_runs_history ON patrol_runs(stream_id, created_at, id);
CREATE INDEX IF NOT EXISTS idx_patrol_runs_work ON patrol_runs(phase, lease_until);

CREATE TABLE IF NOT EXISTS patrol_control (
  device_key TEXT PRIMARY KEY,
  owner TEXT NOT NULL DEFAULT '',
  epoch INTEGER NOT NULL DEFAULT 0,
  lease_until INTEGER NOT NULL DEFAULT 0,
  manual_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS patrol_windows (
  run_id TEXT NOT NULL,
  stream_id TEXT NOT NULL REFERENCES streams(id) ON DELETE CASCADE,
  started_at INTEGER NOT NULL,
  ended_at INTEGER NOT NULL DEFAULT 0,
  calibration_version INTEGER NOT NULL DEFAULT 0,
  calibration_eligible INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(run_id, stream_id)
);
CREATE INDEX IF NOT EXISTS idx_patrol_windows_stream ON patrol_windows(stream_id, ended_at, started_at);

CREATE TABLE IF NOT EXISTS patrol_points (
  run_id TEXT NOT NULL REFERENCES patrol_runs(id) ON DELETE CASCADE,
  ordinal INTEGER NOT NULL,
  capture_state TEXT NOT NULL DEFAULT 'pending',
  vision_state TEXT NOT NULL DEFAULT 'pending',
  model_state TEXT NOT NULL DEFAULT 'off',
  image_ref TEXT NOT NULL DEFAULT '',
  previous_ref TEXT NOT NULL DEFAULT '',
  result TEXT NOT NULL DEFAULT '{}',
  worker TEXT NOT NULL DEFAULT '',
  lease_until INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(run_id, ordinal)
);
CREATE INDEX IF NOT EXISTS idx_patrol_points_work ON patrol_points(vision_state, model_state, lease_until);

CREATE TABLE IF NOT EXISTS patrol_references (
  stream_id TEXT NOT NULL REFERENCES patrol_plans(stream_id) ON DELETE CASCADE,
  version TEXT NOT NULL,
  view_ref TEXT NOT NULL,
  latest_ref TEXT NOT NULL,
  captured_at INTEGER NOT NULL,
  PRIMARY KEY(stream_id, version)
);

CREATE TABLE IF NOT EXISTS patrol_captures (
  ref_id TEXT PRIMARY KEY REFERENCES media_refs(ref_id) ON DELETE CASCADE,
  metadata TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS patrol_alternate_views (
  stream_id TEXT NOT NULL,
  version TEXT NOT NULL,
  view_ref TEXT NOT NULL,
  captured_at INTEGER NOT NULL,
  PRIMARY KEY(stream_id, version),
  FOREIGN KEY(stream_id, version) REFERENCES patrol_references(stream_id, version) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_patrol_alternate_view_ref ON patrol_alternate_views(view_ref);
CREATE INDEX IF NOT EXISTS idx_patrol_points_image ON patrol_points(image_ref);
CREATE INDEX IF NOT EXISTS idx_patrol_points_previous ON patrol_points(previous_ref);
CREATE INDEX IF NOT EXISTS idx_patrol_reference_view ON patrol_references(view_ref);
CREATE INDEX IF NOT EXISTS idx_patrol_reference_latest ON patrol_references(latest_ref);
CREATE TABLE IF NOT EXISTS patrol_requests (
  stream_id TEXT NOT NULL REFERENCES streams(id) ON DELETE CASCADE,
  request_key TEXT NOT NULL,
  run_id TEXT NOT NULL REFERENCES patrol_runs(id) ON DELETE CASCADE,
  PRIMARY KEY(stream_id, request_key)
);
