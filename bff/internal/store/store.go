package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

// BBox is a normalized (0-1) bounding box attached to business events so the
// frontend can draw the pet/person location on alarm snapshots.
type BBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type Store struct {
	db     *Database
	dbPath string
}

type Stream struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	MiDeviceID         string `json:"mi_device_id"`
	InternalRTSPURL    string `json:"internal_rtsp_url"`
	AnalysisResolution string `json:"analysis_resolution"`
	AnalysisFPS        int    `json:"analysis_fps"`
	Mode               string `json:"mode"`
	Enabled            bool   `json:"enabled"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
}

type Calibration struct {
	ID           int64          `json:"id"`
	StreamID     string         `json:"stream_id"`
	Version      int            `json:"version"`
	PresetID     int            `json:"preset_id"`
	ResolutionW  int            `json:"resolution_w"`
	ResolutionH  int            `json:"resolution_h"`
	PolygonsJSON string         `json:"-"`
	Polygons     map[string]any `json:"polygons"`
	SnapshotRef  string         `json:"snapshot_ref"`
	CreatedAt    int64          `json:"created_at"`
}

type DetectionEventRow struct {
	EventID            string  `json:"event_id"`
	SessionID          string  `json:"session_id"`
	StreamID           string  `json:"stream_id"`
	Type               string  `json:"type"`
	Confidence         float64 `json:"confidence"`
	BBoxJSON           string  `json:"bbox_json"`
	TrackID            string  `json:"track_id"`
	PTS                int64   `json:"pts"`
	WallTimeMS         int64   `json:"wall_time_ms"`
	CalibrationVersion int     `json:"calibration_version"`
	ModelVersion       string  `json:"model_version"`
	PayloadJSON        string  `json:"payload_json"`
	CreatedAt          int64   `json:"created_at"`
}

type BusinessEvent struct {
	ID                string         `json:"id"`
	StreamID          string         `json:"stream_id"`
	EventType         string         `json:"event_type"`
	Severity          string         `json:"severity"`
	DedupKey          string         `json:"dedup_key"`
	DetectionEventIDs []string       `json:"detection_event_ids"`
	Summary           string         `json:"summary"`
	Status            string         `json:"status"`
	SnapshotURL       string         `json:"snapshot_url,omitempty"`
	ClipURL           string         `json:"clip_url,omitempty"`
	ClipMIMEType      string         `json:"clip_mime_type,omitempty"`
	ClipStatus        string         `json:"clip_status,omitempty"`
	ClipStartWallMS   int64          `json:"clip_start_wall_ms,omitempty"`
	ClipEndWallMS     int64          `json:"clip_end_wall_ms,omitempty"`
	BBox              *BBox          `json:"bbox,omitempty"`
	BBoxType          string         `json:"bbox_type,omitempty"`
	OccurredAt        int64          `json:"occurred_at"`
	CreatedAt         int64          `json:"created_at"`
	RuleID            string         `json:"rule_id,omitempty"`
	RuleName          string         `json:"rule_name,omitempty"`
	RuleVersion       int            `json:"rule_version,omitempty"`
	TriggerEvidence   map[string]any `json:"trigger_evidence,omitempty"`
	snapshotMatched   bool
}

const MatchedSnapshotKind = "analysis_snapshot"

type AlertSnapshotEvidence struct {
	DetectionID string `json:"detection_id"`
	BBox        *BBox  `json:"bbox,omitempty"`
	Type        string `json:"type,omitempty"`
	WithBox     bool   `json:"with_box"`
}

func (be *BusinessEvent) SnapshotEvidence() (AlertSnapshotEvidence, bool) {
	value, ok := be.TriggerEvidence["snapshot"]
	if !ok {
		return AlertSnapshotEvidence{}, false
	}
	if result, ok := value.(AlertSnapshotEvidence); ok {
		return result, true
	}
	raw, err := json.Marshal(value)
	var result AlertSnapshotEvidence
	if err != nil || json.Unmarshal(raw, &result) != nil {
		return AlertSnapshotEvidence{}, false
	}
	return result, true
}

func (s *Store) AlertDetectionGeometry(ctx context.Context, streamID, detectionID string) (*BBox, string, error) {
	var detectionType, geometry string
	err := s.db.QueryRowContext(ctx, `SELECT type, COALESCE(bbox_json,'') FROM detection_events WHERE event_id = ? AND stream_id = ?`,
		detectionID, streamID).Scan(&detectionType, &geometry)
	if err != nil {
		return nil, "", err
	}
	var box BBox
	if json.Unmarshal([]byte(geometry), &box) != nil || box.W <= 0 || box.H <= 0 {
		return nil, detectionType, nil
	}
	return &box, detectionType, nil
}

type MediaRef struct {
	RefID           string `json:"ref_id"`
	BusinessEventID string `json:"business_event_id"`
	StreamID        string `json:"stream_id"`
	Kind            string `json:"kind"`
	Path            string `json:"path"`
	StartPTS        int64  `json:"start_pts"`
	EndPTS          int64  `json:"end_pts"`
	StartWallMS     int64  `json:"start_wall_ms,omitempty"`
	EndWallMS       int64  `json:"end_wall_ms,omitempty"`
	ExpiresAt       int64  `json:"expires_at"`
	CreatedAt       int64  `json:"created_at"`
}

type OutboxItem struct {
	ID              string `json:"id"`
	BusinessEventID string `json:"business_event_id"`
	Channel         string `json:"channel"`
	PayloadJSON     string `json:"payload_json"`
	Status          string `json:"status"`
	Attempts        int    `json:"attempts"`
	NextAttemptAt   int64  `json:"next_attempt_at"`
	LastError       string `json:"last_error"`
	CreatedAt       int64  `json:"created_at"`
}

// Options selects the business database. Both BFF and media must use the same
// backend and, for PostgreSQL, the same database URL.
type Options struct {
	Driver      string
	Path        string
	DatabaseURL string
}

func normalizeDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", "sqlite", "sqlite3":
		return "sqlite"
	case "postgres", "postgresql", "pgsql":
		return "postgres"
	default:
		return ""
	}
}

func Open(dbPath, migrationSQL string) (*Store, error) {
	return OpenWithOptions(Options{Driver: "sqlite", Path: dbPath}, migrationSQL)
}

// OpenWithOptions runs the dialect's schema and compatible column upgrades.
// migrationSQL uses the SQLite schema syntax; identity and numeric types are
// adapted for PostgreSQL before executing the migration.
func OpenWithOptions(opts Options, migrationSQL string) (*Store, error) {
	driver := normalizeDriver(opts.Driver)
	if driver == "" {
		return nil, fmt.Errorf("unsupported database driver")
	}
	dsn := opts.DatabaseURL
	if driver == "sqlite" {
		if opts.Path == "" {
			return nil, fmt.Errorf("SQLite database path is required")
		}
		if opts.Path != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(opts.Path), 0o755); err != nil {
				return nil, err
			}
		}
		dsn = opts.Path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
		if opts.Path == ":memory:" {
			dsn = ":memory:?_pragma=busy_timeout(5000)"
		}
	} else if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("PostgreSQL database URL is required")
	}
	raw, err := sql.Open(driver, dsn)
	if err != nil {
		if driver == "postgres" {
			return nil, fmt.Errorf("invalid PostgreSQL connection configuration")
		}
		return nil, err
	}
	db := &Database{DB: raw, driver: driver}
	if driver == "sqlite" && opts.Path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	if driver == "postgres" {
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		if driver == "postgres" {
			return nil, fmt.Errorf("cannot connect to PostgreSQL: %s", ConnectionFailureReason(err))
		}
		return nil, err
	}
	if driver == "postgres" {
		migrationSQL = strings.NewReplacer("INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY", "INTEGER", "BIGINT", "REAL", "DOUBLE PRECISION").Replace(migrationSQL)
		// BFF and media may start simultaneously and both own the segments
		// table. Serialize their schema setup to avoid catalog creation races.
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(196322551)`); err == nil {
			_, err = tx.ExecContext(ctx, migrationSQL)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `ALTER TABLE calibrations ADD COLUMN IF NOT EXISTS snapshot_ref TEXT DEFAULT ''; ALTER TABLE media_refs ADD COLUMN IF NOT EXISTS start_wall_ms BIGINT; ALTER TABLE media_refs ADD COLUMN IF NOT EXISTS end_wall_ms BIGINT;`)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `ALTER TABLE streams ADD COLUMN IF NOT EXISTS analysis_resolution TEXT NOT NULL DEFAULT 'original'; ALTER TABLE streams ADD COLUMN IF NOT EXISTS analysis_fps BIGINT NOT NULL DEFAULT 0;`)
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("PostgreSQL schema migration failed: %w", err)
		}
	} else if _, err := db.ExecContext(ctx, migrationSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{db: db, dbPath: opts.Path}
	if driver == "sqlite" {
		if err := s.ensureStreamAnalysisSettings(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
		s.ensureCalibrationSnapshotRef(ctx)
		if err := s.ensureMediaRefWallTimes(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := s.ensureBusinessEventRuleEvidence(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.EnsureAlertRuleSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.seedDefaults(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) ensureStreamAnalysisSettings(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(streams)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	if !columns["analysis_resolution"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE streams ADD COLUMN analysis_resolution TEXT NOT NULL DEFAULT 'original'`); err != nil {
			return err
		}
	}
	if !columns["analysis_fps"] {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE streams ADD COLUMN analysis_fps INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func ValidAnalysisResolution(value string) bool {
	switch value {
	case "", "original", "1080p", "720p", "480p", "360p":
		return true
	default:
		return false
	}
}

func ValidAnalysisFPS(value int) bool { return value == 0 || value >= 1 && value <= 15 }

func (s *Store) Driver() string { return s.db.driver }
func (s *Store) DBPath() string { return s.dbPath }

// ensureCalibrationSnapshotRef adds the snapshot_ref column to calibrations if
// it is missing (older databases created before the column was introduced).
// Any error is intentionally ignored: the column may already exist or the
// database may be read-only; callers tolerate a missing snapshot_ref by
// defaulting to an empty string via COALESCE in SELECTs.
func (s *Store) ensureCalibrationSnapshotRef(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(calibrations)`)
	if err != nil {
		return
	}
	defer rows.Close()
	has := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return
		}
		if name == "snapshot_ref" {
			has = true
			break
		}
	}
	_ = rows.Close()
	if !has {
		_, _ = s.db.ExecContext(ctx, `ALTER TABLE calibrations ADD COLUMN snapshot_ref TEXT DEFAULT ''`)
	}
}

func (s *Store) Close() error {
	return s.db.Close()
}

// Older media refs stored the requested event window in start_pts/end_pts.
// Nullable wall-time columns keep those estimates distinct from actual exports.
func (s *Store) ensureMediaRefWallTimes(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(media_refs)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, column := range []string{"start_wall_ms", "end_wall_ms"} {
		if !columns[column] {
			if _, err := s.db.ExecContext(ctx, `ALTER TABLE media_refs ADD COLUMN `+column+` INTEGER`); err != nil {
				return err
			}
		}
	}
	return nil
}

func mediaRefWallTimes(ref MediaRef) (any, any) {
	if ref.StartWallMS > 0 && ref.EndWallMS > ref.StartWallMS {
		return ref.StartWallMS, ref.EndWallMS
	}
	return nil, nil
}

func (s *Store) DB() *Database {
	return s.db
}

func (s *Store) seedDefaults(ctx context.Context) error {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM streams`).Scan(&count); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	if count == 0 {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO streams (id, name, mi_device_id, internal_rtsp_url, mode, enabled, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			"cam1", "客厅主摄 (Demo)", "", "mock://cam1", "home", 1, now, now,
		)
		if err != nil {
			return err
		}
		defaultPolys := `{"rest_zones":[{"name":"沙发","points":[[0.06,0.47],[0.33,0.47],[0.33,0.74],[0.06,0.74]]}],"danger_zones":[{"name":"阳台禁区","points":[[0.69,0.42],[0.94,0.42],[0.94,0.81],[0.69,0.81]]}],"cat_zones":[{"name":"餐桌","points":[[0.38,0.52],[0.58,0.52],[0.58,0.72],[0.38,0.72]]}]}`
		_, _ = s.db.ExecContext(ctx,
			`INSERT INTO calibrations (stream_id, version, preset_id, resolution_w, resolution_h, polygons_json, created_at)
			 VALUES (?, 1, 0, 640, 360, ?, ?) ON CONFLICT DO NOTHING`,
			"cam1", defaultPolys, now,
		)
	}
	var setCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'notifications'`).Scan(&setCount)
	if setCount == 0 {
		defNotif := `{"channels":["console"],"webhook_url":"","feishu_webhook":"","retain_days":7,"enabled_detectors":["person","pet","pose","fire","smoke","audio","stgcn"]}`
		_, _ = s.db.ExecContext(ctx,
			`INSERT INTO settings (key, value_json, updated_at) VALUES ('notifications', ?, ?) ON CONFLICT DO NOTHING`,
			defNotif, now,
		)
	}
	return nil
}

func (s *Store) ListStreams(ctx context.Context) ([]Stream, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, COALESCE(mi_device_id,''), internal_rtsp_url, COALESCE(analysis_resolution,'original'), COALESCE(analysis_fps,0), mode, enabled, created_at, updated_at
		 FROM streams ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stream
	for rows.Next() {
		var st Stream
		var en int
		if err := rows.Scan(&st.ID, &st.Name, &st.MiDeviceID, &st.InternalRTSPURL, &st.AnalysisResolution, &st.AnalysisFPS, &st.Mode, &en, &st.CreatedAt, &st.UpdatedAt); err != nil {
			return nil, err
		}
		st.Enabled = en != 0
		out = append(out, st)
	}
	return out, nil
}

func (s *Store) GetStream(ctx context.Context, id string) (*Stream, error) {
	var st Stream
	var en int
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, COALESCE(mi_device_id,''), internal_rtsp_url, COALESCE(analysis_resolution,'original'), COALESCE(analysis_fps,0), mode, enabled, created_at, updated_at
		 FROM streams WHERE id = ?`, id).
		Scan(&st.ID, &st.Name, &st.MiDeviceID, &st.InternalRTSPURL, &st.AnalysisResolution, &st.AnalysisFPS, &st.Mode, &en, &st.CreatedAt, &st.UpdatedAt)
	if err != nil {
		return nil, err
	}
	st.Enabled = en != 0
	return &st, nil
}

func (s *Store) UpsertStream(ctx context.Context, st Stream) error {
	now := time.Now().UnixMilli()
	if st.CreatedAt == 0 {
		st.CreatedAt = now
	}
	st.UpdatedAt = now
	if st.Mode == "" {
		st.Mode = "away"
	}
	if st.AnalysisResolution == "" {
		st.AnalysisResolution = "original"
	}
	if !ValidAnalysisResolution(st.AnalysisResolution) || !ValidAnalysisFPS(st.AnalysisFPS) {
		return fmt.Errorf("invalid analysis resolution or FPS")
	}
	en := 0
	if st.Enabled {
		en = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO streams (id, name, mi_device_id, internal_rtsp_url, analysis_resolution, analysis_fps, mode, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   name=excluded.name, mi_device_id=excluded.mi_device_id,
		   internal_rtsp_url=excluded.internal_rtsp_url, analysis_resolution=excluded.analysis_resolution,
		   analysis_fps=excluded.analysis_fps, mode=excluded.mode,
		   enabled=excluded.enabled, updated_at=excluded.updated_at`,
		st.ID, st.Name, st.MiDeviceID, st.InternalRTSPURL, st.AnalysisResolution, st.AnalysisFPS, st.Mode, en, st.CreatedAt, st.UpdatedAt,
	)
	return err
}

func (s *Store) UpdateStreamMode(ctx context.Context, id, mode string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE streams SET mode = ?, updated_at = ? WHERE id = ?`,
		mode, time.Now().UnixMilli(), id,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) GetLatestCalibration(ctx context.Context, streamID string) (*Calibration, error) {
	return latestCalibration(ctx, s.db, streamID)
}

func latestCalibration(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, streamID string) (*Calibration, error) {
	return scanCalibration(db.QueryRowContext(ctx, selectCalibration+` WHERE stream_id = ? ORDER BY version DESC LIMIT 1`, streamID))
}

const selectCalibration = `SELECT id, stream_id, version, COALESCE(preset_id,0), resolution_w, resolution_h,
	polygons_json, COALESCE(snapshot_ref,''), created_at FROM calibrations`

func scanCalibration(row interface{ Scan(...any) error }) (*Calibration, error) {
	var c Calibration
	if err := row.Scan(&c.ID, &c.StreamID, &c.Version, &c.PresetID, &c.ResolutionW, &c.ResolutionH, &c.PolygonsJSON, &c.SnapshotRef, &c.CreatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(c.PolygonsJSON), &c.Polygons); err != nil {
		return nil, fmt.Errorf("invalid stored calibration geometry")
	}
	if c.Polygons == nil {
		c.Polygons = map[string]any{}
	}
	normalizeLegacyZones(&c)
	return &c, nil
}

// ListCalibrations returns all calibration versions for a stream, newest first.
func (s *Store) ListCalibrations(ctx context.Context, streamID string) ([]Calibration, error) {
	rows, err := s.db.QueryContext(ctx, selectCalibration+` WHERE stream_id = ? ORDER BY version DESC`, streamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Calibration
	for rows.Next() {
		c, err := scanCalibration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CalibrationPendingKey identifies durable analyzer work, committed with the
// configuration so a crash cannot leave a saved version without a retry.
func CalibrationPendingKey(streamID string) string { return "stream:calibration:pending:" + streamID }

func (s *Store) CalibrationPending(ctx context.Context, streamID string) (bool, error) {
	value, err := s.GetSetting(ctx, CalibrationPendingKey(streamID))
	if err == sql.ErrNoRows {
		return false, nil
	}
	return value != "", err
}

// MarkLatestCalibrationPending is used when a delayed session open used an old
// version. The conditional upsert cannot overwrite newer work from another BFF.
func (s *Store) MarkLatestCalibrationPending(ctx context.Context, streamID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value_json, updated_at)
		 SELECT ?, CAST(MAX(version) AS TEXT), ? FROM calibrations WHERE stream_id = ? HAVING MAX(version) IS NOT NULL
		 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at
		 WHERE CASE WHEN settings.value_json = 'pending' THEN 0 ELSE CAST(settings.value_json AS BIGINT) END <= CAST(excluded.value_json AS BIGINT)`,
		CalibrationPendingKey(streamID), time.Now().UnixMilli(), streamID)
	return err
}

func (s *Store) SaveCalibration(ctx context.Context, streamID string, presetID, resW, resH int, polygons map[string]any, snapshotRef string) (*Calibration, error) {
	return s.saveCalibration(ctx, streamID, presetID, resW, resH, polygons, snapshotRef, false)
}

// SaveCalibrationForApply atomically saves both configuration and pending work.
func (s *Store) SaveCalibrationForApply(ctx context.Context, streamID string, presetID, resW, resH int, polygons map[string]any, snapshotRef string) (*Calibration, error) {
	return s.saveCalibration(ctx, streamID, presetID, resW, resH, polygons, snapshotRef, true)
}

func (s *Store) saveCalibration(ctx context.Context, streamID string, presetID, resW, resH int, polygons map[string]any, snapshotRef string, pending bool) (*Calibration, error) {
	tx, err := s.beginCalibrationWrite(ctx, streamID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	previous, err := latestCalibration(ctx, tx, streamID)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	version := 1
	if previous != nil {
		version = previous.Version + 1
	}
	polygons, err = PrepareCalibrationZones(streamID, version, polygons, previous)
	if err != nil {
		return nil, err
	}
	return insertCalibration(ctx, tx, Calibration{
		StreamID: streamID, Version: version, PresetID: presetID, ResolutionW: resW, ResolutionH: resH,
		Polygons: polygons, SnapshotRef: snapshotRef,
	}, pending)
}

func insertCalibration(ctx context.Context, tx *Transaction, cal Calibration, pending bool) (*Calibration, error) {
	raw, err := json.Marshal(cal.Polygons)
	if err != nil {
		return nil, err
	}
	cal.PolygonsJSON = string(raw)
	cal.CreatedAt = time.Now().UnixMilli()
	err = tx.QueryRowContext(ctx,
		`INSERT INTO calibrations (stream_id, version, preset_id, resolution_w, resolution_h, polygons_json, snapshot_ref, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		cal.StreamID, cal.Version, cal.PresetID, cal.ResolutionW, cal.ResolutionH, cal.PolygonsJSON, cal.SnapshotRef, cal.CreatedAt,
	).Scan(&cal.ID)
	if err != nil {
		return nil, err
	}
	if pending {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
			CalibrationPendingKey(cal.StreamID), strconv.Itoa(cal.Version), cal.CreatedAt); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &cal, nil
}

func (s *Store) InsertDetectionEvent(ctx context.Context, d DetectionEventRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO detection_events
		 (event_id, session_id, stream_id, type, confidence, bbox_json, track_id, pts, wall_time_ms, calibration_version, model_version, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		d.EventID, d.SessionID, d.StreamID, d.Type, d.Confidence, d.BBoxJSON, d.TrackID, d.PTS,
		d.WallTimeMS, d.CalibrationVersion, d.ModelVersion, d.PayloadJSON, d.CreatedAt,
	)
	return err
}

func (s *Store) InsertBusinessEvent(ctx context.Context, be BusinessEvent) (bool, error) {
	return s.InsertBusinessEventWithOutbox(ctx, be, nil)
}

// InsertBusinessEventWithOutbox persists the alert and its notifications together.
func (s *Store) InsertBusinessEventWithOutbox(ctx context.Context, be BusinessEvent, items []OutboxItem) (bool, error) {
	return s.InsertBusinessEventWithOutboxAndClip(ctx, be, items, false)
}

// InsertBusinessEventWithOutboxAndClip also schedules a durable clip archive.
// The post-event recording must exist before the archive worker runs.
func (s *Store) InsertBusinessEventWithOutboxAndClip(ctx context.Context, be BusinessEvent, items []OutboxItem, archiveClip bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	idsRaw, _ := json.Marshal(be.DetectionEventIDs)
	evidenceRaw, err := json.Marshal(be.TriggerEvidence)
	if err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO business_events
		 (id, stream_id, event_type, severity, dedup_key, detection_event_ids_json, summary, status, occurred_at, created_at, rule_id, rule_name, rule_version, trigger_evidence_json)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		be.ID, be.StreamID, be.EventType, be.Severity, be.DedupKey, string(idsRaw), be.Summary, be.Status, be.OccurredAt, be.CreatedAt,
		be.RuleID, be.RuleName, be.RuleVersion, string(evidenceRaw),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	for _, item := range items {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO notification_outbox (id, business_event_id, channel, payload_json, status, attempts, next_attempt_at, last_error, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			item.ID, be.ID, item.Channel, item.PayloadJSON, item.Status, item.Attempts,
			item.NextAttemptAt, item.LastError, item.CreatedAt); err != nil {
			return false, err
		}
	}
	if archiveClip {
		if _, err := tx.ExecContext(ctx, `INSERT INTO event_clip_jobs (business_event_id, stream_id, occurred_at, next_attempt_at) VALUES (?, ?, ?, ?)`,
			be.ID, be.StreamID, be.OccurredAt, be.OccurredAt+25000); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (s *Store) UpdateBusinessEventStatus(ctx context.Context, id, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE business_events SET status = ? WHERE id = ?`, status, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) InsertMediaRef(ctx context.Context, ref MediaRef) error {
	startWallMS, endWallMS := mediaRefWallTimes(ref)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO media_refs (ref_id, business_event_id, stream_id, kind, path, start_pts, end_pts, start_wall_ms, end_wall_ms, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ref.RefID, ref.BusinessEventID, ref.StreamID, ref.Kind, ref.Path, ref.StartPTS, ref.EndPTS, startWallMS, endWallMS, ref.ExpiresAt, ref.CreatedAt,
	)
	return err
}

func (s *Store) GetMediaRef(ctx context.Context, refID string) (*MediaRef, error) {
	var r MediaRef
	err := s.db.QueryRowContext(ctx,
		`SELECT ref_id, COALESCE(business_event_id,''), stream_id, kind, path, COALESCE(start_pts,0), COALESCE(end_pts,0), COALESCE(start_wall_ms,0), COALESCE(end_wall_ms,0), COALESCE(expires_at,0), created_at
		 FROM media_refs WHERE ref_id = ?`, refID).
		Scan(&r.RefID, &r.BusinessEventID, &r.StreamID, &r.Kind, &r.Path, &r.StartPTS, &r.EndPTS, &r.StartWallMS, &r.EndWallMS, &r.ExpiresAt, &r.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListBusinessEvents(ctx context.Context, streamID, eventType string, fromMS, toMS int64, limit int) ([]BusinessEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	filter := BusinessEventFilter{StreamID: streamID, EventType: eventType, FromMS: fromMS, ToMS: toMS}
	list, err := s.queryBusinessEvents(ctx, filter, limit, 0)
	if err != nil {
		return nil, err
	}
	s.enrichBusinessEvents(ctx, list)
	return list, nil
}

func (s *Store) DeleteStream(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{
		`UPDATE patrol_control SET owner='',epoch=epoch+1,lease_until=0 WHERE owner IN (SELECT id FROM patrol_runs WHERE stream_id=?)`,
		`DELETE FROM patrol_points WHERE run_id IN (SELECT id FROM patrol_runs WHERE stream_id=?)`,
		`DELETE FROM patrol_requests WHERE stream_id=?`,
		`DELETE FROM patrol_windows WHERE stream_id=?`,
		`DELETE FROM patrol_runs WHERE stream_id=?`,
		`DELETE FROM patrol_references WHERE stream_id=?`,
		`DELETE FROM patrol_plans WHERE stream_id=?`,
		`UPDATE media_refs SET kind='patrol' WHERE stream_id=? AND kind='patrol_protected'`,
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM streams WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_clip_jobs WHERE stream_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RecordFalsePositive(ctx context.Context, streamID, eventType, cell, businessEventID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO false_positive_feedback (stream_id, event_type, cell, business_event_id, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		streamID, eventType, cell, businessEventID, time.Now().UnixMilli(),
	)
	return err
}

func (s *Store) CountRecentFalsePositives(ctx context.Context, streamID, eventType, cell string, sinceMS int64) int {
	var cnt int
	_ = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM false_positive_feedback
		 WHERE stream_id = ? AND event_type = ? AND cell = ? AND created_at >= ?`,
		streamID, eventType, cell, sinceMS,
	).Scan(&cnt)
	return cnt
}

func (s *Store) ListOutbox(ctx context.Context, limit int) ([]OutboxItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, business_event_id, channel, payload_json, status, attempts, COALESCE(next_attempt_at,0), COALESCE(last_error,''), created_at
		 FROM notification_outbox ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []OutboxItem
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.BusinessEventID, &it.Channel, &it.PayloadJSON, &it.Status, &it.Attempts, &it.NextAttemptAt, &it.LastError, &it.CreatedAt); err == nil {
			items = append(items, it)
		}
	}
	return items, nil
}

func (s *Store) RetryOutboxItem(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE notification_outbox SET status = 'pending', next_attempt_at = 0, last_error = '' WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) PurgeOldDetections(ctx context.Context, beforeMS int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM detection_events WHERE wall_time_ms < ?`, beforeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

var ErrEventClearDeprecated = errors.New("event clearing is no longer supported; use database cleanup preview and confirmation")

// ClearEventsData no longer performs an unconditional deletion that could remove
// calibration references or pending alert work.
//
// Deprecated: use PreviewDatabaseCleanup and CleanupDatabase to apply the
// protected retention policy with an explicit scope and cutoff.
func (s *Store) ClearEventsData(ctx context.Context) (map[string]int64, error) {
	return nil, ErrEventClearDeprecated
}

type StreamPreset struct {
	ID        int64  `json:"id"`
	StreamID  string `json:"stream_id"`
	PresetID  int    `json:"preset_id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"created_at"`
}

func (s *Store) ListPresets(ctx context.Context, streamID string) ([]StreamPreset, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, stream_id, preset_id, name, created_at FROM stream_presets WHERE stream_id = ? ORDER BY preset_id ASC`,
		streamID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StreamPreset
	for rows.Next() {
		var p StreamPreset
		if err := rows.Scan(&p.ID, &p.StreamID, &p.PresetID, &p.Name, &p.CreatedAt); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) UpsertPreset(ctx context.Context, streamID string, presetID int, name string) error {
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO stream_presets (stream_id, preset_id, name, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(stream_id, preset_id) DO UPDATE SET name=excluded.name`,
		streamID, presetID, name, now,
	)
	return err
}

func (s *Store) DeletePreset(ctx context.Context, streamID string, presetID int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM stream_presets WHERE stream_id = ? AND preset_id = ?`, streamID, presetID)
	return err
}

func (s *Store) GetBusinessEvent(ctx context.Context, id string) (*BusinessEvent, error) {
	var be BusinessEvent
	var idsRaw, evidenceRaw string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, stream_id, event_type, severity, dedup_key, detection_event_ids_json, COALESCE(summary,''), status, occurred_at, created_at, COALESCE(rule_id,''), COALESCE(rule_name,''), COALESCE(rule_version,0), COALESCE(trigger_evidence_json,'{}')
		 FROM business_events WHERE id = ?`, id).
		Scan(&be.ID, &be.StreamID, &be.EventType, &be.Severity, &be.DedupKey, &idsRaw, &be.Summary, &be.Status, &be.OccurredAt, &be.CreatedAt, &be.RuleID, &be.RuleName, &be.RuleVersion, &evidenceRaw)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(idsRaw), &be.DetectionEventIDs)
	_ = json.Unmarshal([]byte(evidenceRaw), &be.TriggerEvidence)
	s.attachMediaURLs(ctx, &be)
	s.attachDetectionBBox(ctx, &be)
	return &be, nil
}

func (s *Store) attachMediaURLs(ctx context.Context, be *BusinessEvent) {
	rows, err := s.db.QueryContext(ctx, `SELECT ref_id, kind, path, COALESCE(start_wall_ms,0), COALESCE(end_wall_ms,0) FROM media_refs WHERE business_event_id = ?`, be.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var refID, kind, path string
		var startWallMS, endWallMS int64
		if err := rows.Scan(&refID, &kind, &path, &startWallMS, &endWallMS); err == nil {
			switch kind {
			case "snapshot", MatchedSnapshotKind:
				be.SnapshotURL = "/api/media/" + refID
				be.snapshotMatched = kind == MatchedSnapshotKind
			case "clip":
				be.ClipURL = "/api/media/" + refID
				be.ClipStatus = "ready"
				be.ClipMIMEType = "video/mp4"
				if ext := strings.ToLower(filepath.Ext(path)); ext == ".jpg" || ext == ".jpeg" {
					be.ClipMIMEType = "image/jpeg"
				} else if startWallMS > 0 && endWallMS > startWallMS {
					be.ClipStartWallMS = startWallMS
					be.ClipEndWallMS = endWallMS
				}
			}
		}
	}
	_ = rows.Close()
	if be.ClipURL == "" {
		_ = s.db.QueryRowContext(ctx, `SELECT status FROM event_clip_jobs WHERE business_event_id = ?`, be.ID).Scan(&be.ClipStatus)
	}
}

// attachDetectionBBox attaches the bounding box of the first linked detection
// event (normalized 0-1) and its type (e.g. "PET"/"PERSON") to a business
// event so the frontend can annotate alarm snapshots. Missing detections,
// empty bbox_json and unmarshal failures are ignored.
func (s *Store) attachDetectionBBox(ctx context.Context, be *BusinessEvent) {
	if evidence, ok := be.SnapshotEvidence(); ok {
		if be.snapshotMatched {
			be.BBox, be.BBoxType = evidence.BBox, evidence.Type
		}
		return
	}
	if len(be.DetectionEventIDs) == 0 {
		return
	}
	var detType, bboxRaw string
	err := s.db.QueryRowContext(ctx,
		`SELECT type, COALESCE(bbox_json,'') FROM detection_events WHERE event_id = ?`,
		be.DetectionEventIDs[0],
	).Scan(&detType, &bboxRaw)
	if err != nil {
		return
	}
	if bboxRaw == "" {
		return
	}
	var bb *BBox
	if json.Unmarshal([]byte(bboxRaw), &bb) == nil && bb != nil {
		be.BBox = bb
		be.BBoxType = detType
	}
}

func (s *Store) EnqueueOutbox(ctx context.Context, item OutboxItem) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO notification_outbox (id, business_event_id, channel, payload_json, status, attempts, next_attempt_at, last_error, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		item.ID, item.BusinessEventID, item.Channel, item.PayloadJSON, item.Status, item.Attempts, item.NextAttemptAt, item.LastError, item.CreatedAt,
	)
	return err
}

func (s *Store) FetchDueOutbox(ctx context.Context, nowMS int64, limit int) ([]OutboxItem, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, business_event_id, channel, payload_json, status, attempts, COALESCE(next_attempt_at,0), COALESCE(last_error,''), created_at
		 FROM notification_outbox
		 WHERE status = 'pending' AND COALESCE(next_attempt_at, 0) <= ?
		 ORDER BY created_at ASC LIMIT ?`, nowMS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []OutboxItem
	for rows.Next() {
		var it OutboxItem
		if err := rows.Scan(&it.ID, &it.BusinessEventID, &it.Channel, &it.PayloadJSON, &it.Status, &it.Attempts, &it.NextAttemptAt, &it.LastError, &it.CreatedAt); err == nil {
			items = append(items, it)
		}
	}
	return items, nil
}

func (s *Store) MarkOutboxSent(ctx context.Context, id, businessEventID string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE notification_outbox SET status = 'sent', attempts = attempts + 1, next_attempt_at = 0, last_error = '' WHERE id = ?`, id)
	_, _ = s.db.ExecContext(ctx, `UPDATE business_events SET status = 'notified' WHERE id = ? AND status = 'open'`, businessEventID)
}

func (s *Store) MarkOutboxRetry(ctx context.Context, id string, attempts int, nextAttemptMS int64, lastErr string, dead bool) {
	status := "pending"
	if dead {
		status = "failed"
	}
	_, _ = s.db.ExecContext(ctx,
		`UPDATE notification_outbox SET status = ?, attempts = ?, next_attempt_at = ?, last_error = ? WHERE id = ?`,
		status, attempts, nextAttemptMS, lastErr, id,
	)
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, key).Scan(&val)
	return val, err
}

func (s *Store) PutSetting(ctx context.Context, key, valJSON string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		key, valJSON, time.Now().UnixMilli(),
	)
	return err
}

// DeleteSettingIfValue removes a setting only while it still contains the
// expected value, preventing a delayed cleanup from deleting a newer marker.
func (s *Store) DeleteSettingIfValue(ctx context.Context, key, expected string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ? AND value_json = ?`, key, expected)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) ListDetectionsBetween(ctx context.Context, fromMS, toMS int64) ([]DetectionEventRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT event_id, session_id, stream_id, type, confidence, COALESCE(bbox_json,''), COALESCE(track_id,''), pts, wall_time_ms, calibration_version, COALESCE(model_version,''), COALESCE(payload_json,'{}'), created_at
		 FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ? ORDER BY wall_time_ms ASC LIMIT 10000`,
		fromMS, toMS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DetectionEventRow
	for rows.Next() {
		var d DetectionEventRow
		if err := rows.Scan(&d.EventID, &d.SessionID, &d.StreamID, &d.Type, &d.Confidence, &d.BBoxJSON, &d.TrackID, &d.PTS, &d.WallTimeMS, &d.CalibrationVersion, &d.ModelVersion, &d.PayloadJSON, &d.CreatedAt); err == nil {
			out = append(out, d)
		}
	}
	return out, nil
}

// ListRecentDetections returns the most recent detection events for a stream,
// optionally filtered by detection type, with wall_time_ms >= sinceMS.
func (s *Store) ListRecentDetections(ctx context.Context, streamID, detType string, sinceMS int64, limit int, minConfidence ...float64) ([]DetectionEventRow, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 20 {
		limit = 20
	}
	q := `SELECT event_id, session_id, stream_id, type, confidence, COALESCE(bbox_json,''), COALESCE(track_id,''), pts, wall_time_ms, calibration_version, COALESCE(model_version,''), COALESCE(payload_json,'{}'), created_at
		 FROM detection_events WHERE stream_id = ?`
	args := []any{streamID}
	if detType != "" {
		q += " AND type = ?"
		args = append(args, detType)
	}
	if len(minConfidence) > 0 {
		q += " AND confidence >= ? AND confidence <= 1"
		args = append(args, minConfidence[0])
	}
	q += " AND wall_time_ms >= ? ORDER BY wall_time_ms DESC LIMIT ?"
	args = append(args, sinceMS, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DetectionEventRow
	for rows.Next() {
		var d DetectionEventRow
		if err := rows.Scan(&d.EventID, &d.SessionID, &d.StreamID, &d.Type, &d.Confidence, &d.BBoxJSON, &d.TrackID, &d.PTS, &d.WallTimeMS, &d.CalibrationVersion, &d.ModelVersion, &d.PayloadJSON, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
