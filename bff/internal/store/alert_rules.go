package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

var ErrRuleRevisionConflict = errors.New("rule revision conflict")
var ErrRuleLimit = errors.New("rule capacity exceeded")

type AlertRuleRow struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	DefinitionJSON string `json:"-"`
	SchemaVersion  int    `json:"schema_version"`
	Revision       int    `json:"revision"`
	BuiltinKey     string `json:"builtin_key,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	DeletedAt      int64  `json:"deleted_at,omitempty"`
}

const AlertRuleSchema = `
CREATE TABLE IF NOT EXISTS alert_rules (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER NOT NULL,
 definition_json TEXT NOT NULL, schema_version INTEGER NOT NULL, revision INTEGER NOT NULL,
 builtin_key TEXT UNIQUE, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, deleted_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS alert_rule_revisions (
 rule_id TEXT NOT NULL, revision INTEGER NOT NULL, definition_json TEXT NOT NULL,
 changed_at INTEGER NOT NULL, change_source TEXT NOT NULL,
 PRIMARY KEY(rule_id, revision)
);
CREATE TABLE IF NOT EXISTS rule_runtime_state (
 state_key TEXT PRIMARY KEY, state_json TEXT NOT NULL, expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rule_state_expiry ON rule_runtime_state(expires_at);
CREATE TABLE IF NOT EXISTS rule_matches (
 id TEXT PRIMARY KEY, rule_id TEXT NOT NULL, stream_id TEXT NOT NULL,
 detection_event_id TEXT NOT NULL, pts INTEGER NOT NULL, occurred_at INTEGER NOT NULL,
 candidate_json TEXT NOT NULL, created_at INTEGER NOT NULL, completed_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_rule_matches_pending ON rule_matches(completed_at,created_at);
CREATE TABLE IF NOT EXISTS rule_match_failures (
 match_id TEXT PRIMARY KEY REFERENCES rule_matches(id) ON DELETE CASCADE,
 attempts INTEGER NOT NULL, reason TEXT NOT NULL, updated_at INTEGER NOT NULL,
 next_attempt_at INTEGER NOT NULL, failed_at INTEGER NOT NULL DEFAULT 0
);
`

func (s *Store) EnsureAlertRuleSchema(ctx context.Context) error {
	schema := AlertRuleSchema + ruleFrameSchema
	if s.Driver() == "postgres" {
		schema = strings.ReplaceAll(schema, "INTEGER", "BIGINT")
	}
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

const ruleColumns = `id,name,enabled,definition_json,schema_version,revision,COALESCE(builtin_key,''),created_at,updated_at,deleted_at`

func scanAlertRule(row interface{ Scan(...any) error }) (*AlertRuleRow, error) {
	var r AlertRuleRow
	var enabled int
	err := row.Scan(&r.ID, &r.Name, &enabled, &r.DefinitionJSON, &r.SchemaVersion, &r.Revision, &r.BuiltinKey, &r.CreatedAt, &r.UpdatedAt, &r.DeletedAt)
	r.Enabled = enabled != 0
	return &r, err
}
func (s *Store) ListAlertRuleRows(ctx context.Context) ([]AlertRuleRow, error) {
	return s.listAlertRuleRows(ctx, "")
}

func (s *Store) ListEnabledFrameRuleRows(ctx context.Context) ([]AlertRuleRow, error) {
	return s.listAlertRuleRows(ctx, " AND enabled=1 AND schema_version=2 AND builtin_key IS NULL")
}

func (s *Store) listAlertRuleRows(ctx context.Context, condition string) ([]AlertRuleRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE deleted_at=0`+condition+` ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AlertRuleRow{}
	for rows.Next() {
		r, err := scanAlertRule(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *r)
	}
	return result, rows.Err()
}
func (s *Store) GetAlertRuleRow(ctx context.Context, id string) (*AlertRuleRow, error) {
	return scanAlertRule(s.db.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE id=? AND deleted_at=0`, id))
}
func (s *Store) InsertAlertRuleRow(ctx context.Context, r AlertRuleRow, source string, ifMissing bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_rules WHERE deleted_at=0`).Scan(&count); err != nil {
		return false, err
	}
	if count >= 200 && !ifMissing {
		return false, ErrRuleLimit
	}
	var builtin any
	if r.BuiltinKey != "" {
		builtin = r.BuiltinKey
	}
	q := `INSERT INTO alert_rules (id,name,enabled,definition_json,schema_version,revision,builtin_key,created_at,updated_at,deleted_at) VALUES (?,?,?,?,?,?,?,?,?,0)`
	if ifMissing {
		q += ` ON CONFLICT DO NOTHING`
	}
	res, err := tx.ExecContext(ctx, q, r.ID, r.Name, alertRuleBool(r.Enabled), r.DefinitionJSON, r.SchemaVersion, r.Revision, builtin, r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO alert_rule_revisions (rule_id,revision,definition_json,changed_at,change_source) VALUES (?,?,?,?,?)`, r.ID, r.Revision, r.DefinitionJSON, r.UpdatedAt, source); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
func (s *Store) UpdateAlertRuleRow(ctx context.Context, r AlertRuleRow, expected int, source string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE alert_rules SET name=?,enabled=?,definition_json=?,schema_version=?,revision=revision+1,updated_at=?,deleted_at=? WHERE id=? AND revision=? AND deleted_at=0`, r.Name, alertRuleBool(r.Enabled), r.DefinitionJSON, r.SchemaVersion, r.UpdatedAt, r.DeletedAt, r.ID, expected)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrRuleRevisionConflict
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO alert_rule_revisions (rule_id,revision,definition_json,changed_at,change_source) VALUES (?,?,?,?,?)`, r.ID, expected+1, r.DefinitionJSON, r.UpdatedAt, source); err != nil {
		return err
	}
	if r.SchemaVersion == 2 {
		if _, err := tx.ExecContext(ctx, `UPDATE rule_visits SET end_ms=last_ms,end_reason='observation_interrupted'
			WHERE rule_id=? AND revision=? AND end_reason=''`, r.ID, expected); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type RuleMatchRow struct {
	ID               string `json:"id"`
	RuleID           string `json:"rule_id"`
	StreamID         string `json:"stream_id"`
	DetectionEventID string `json:"detection_event_id"`
	PTS              int64  `json:"pts"`
	OccurredAt       int64  `json:"occurred_at"`
	CandidateJSON    string `json:"candidate_json"`
	CreatedAt        int64  `json:"created_at"`
}

// AdvanceRuleRuntime commits rule state, shared cooldown and the durable match
// together. PostgreSQL locks both keys before reading them; SQLite obtains its
// write lock before reading state.
func (s *Store) AdvanceRuleRuntime(ctx context.Context, key, cooldownKey string, expires int64, advance func(string, int64) (string, *RuleMatchRow, error)) error {
	return s.advanceRuleRuntime(ctx, key, cooldownKey, expires, func(_ *Transaction, raw string, lastAlertMS int64) (RuleFrameAdvance, error) {
		state, match, err := advance(raw, lastAlertMS)
		result := RuleFrameAdvance{State: state}
		if match != nil {
			result.Matches = []RuleMatchRow{*match}
		}
		return result, err
	})
}

func (s *Store) advanceRuleRuntime(ctx context.Context, key, cooldownKey string, expires int64, advance func(*Transaction, string, int64) (RuleFrameAdvance, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.Driver() == "postgres" {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, key); err != nil {
			return err
		}
		if cooldownKey != "" {
			if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, cooldownKey); err != nil {
				return err
			}
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO rule_runtime_state (state_key,state_json,expires_at) VALUES (?,'',?) ON CONFLICT(state_key) DO NOTHING`, key, expires)
	if err != nil {
		return err
	}
	if inserted, _ := res.RowsAffected(); inserted > 0 {
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rule_runtime_state`).Scan(&count); err != nil {
			return err
		}
		if count > 20000 {
			return ErrRuleLimit
		}
	}
	var raw string
	if err = tx.QueryRowContext(ctx, `SELECT state_json FROM rule_runtime_state WHERE state_key=?`, key).Scan(&raw); err != nil {
		return err
	}
	var lastAlertMS int64
	if cooldownKey != "" {
		var lastRaw string
		err = tx.QueryRowContext(ctx, `SELECT state_json FROM rule_runtime_state WHERE state_key=?`, cooldownKey).Scan(&lastRaw)
		if err == nil {
			lastAlertMS, err = strconv.ParseInt(lastRaw, 10, 64)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	result, err := advance(tx, raw, lastAlertMS)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE rule_runtime_state SET state_json=?,expires_at=? WHERE state_key=?`, result.State, expires, key); err != nil {
		return err
	}
	for _, visit := range result.Visits {
		if err := saveRuleVisit(ctx, tx, visit); err != nil {
			return err
		}
	}
	for _, m := range result.Matches {
		res, err := tx.ExecContext(ctx, `INSERT INTO rule_matches (id,rule_id,stream_id,detection_event_id,pts,occurred_at,candidate_json,created_at,completed_at) VALUES (?,?,?,?,?,?,?,?,0) ON CONFLICT DO NOTHING`, m.ID, m.RuleID, m.StreamID, m.DetectionEventID, m.PTS, m.OccurredAt, m.CandidateJSON, m.CreatedAt)
		if err != nil {
			return err
		}
		if cooldownKey != "" {
			inserted, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if inserted > 0 {
				if _, err = tx.ExecContext(ctx, `INSERT INTO rule_runtime_state (state_key,state_json,expires_at) VALUES (?,?,?) ON CONFLICT(state_key) DO UPDATE SET state_json=excluded.state_json,expires_at=excluded.expires_at`, cooldownKey, strconv.FormatInt(m.OccurredAt, 10), expires); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}
func (s *Store) ListPendingRuleMatches(ctx context.Context, limit int) ([]RuleMatchRow, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,rule_id,stream_id,detection_event_id,pts,occurred_at,candidate_json,created_at FROM rule_matches WHERE completed_at=0 ORDER BY created_at,id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuleMatchRow{}
	for rows.Next() {
		var m RuleMatchRow
		if err := rows.Scan(&m.ID, &m.RuleID, &m.StreamID, &m.DetectionEventID, &m.PTS, &m.OccurredAt, &m.CandidateJSON, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s *Store) MarkRuleMatchDone(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE rule_matches SET completed_at=? WHERE id=? AND completed_at=0`, time.Now().UnixMilli(), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rule_match_failures WHERE match_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) PruneRuleRuntime(ctx context.Context, now int64) error {
	if err := s.pruneRuleFrames(ctx, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rule_runtime_state WHERE expires_at<?`, now)
	if err != nil {
		return err
	}
	tx, err := s.beginLegacyRetention(ctx)
	if err != nil || tx == nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM rule_matches WHERE completed_at>0 AND completed_at<?`, now-7*24*3600*1000); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) ListRuleObservations(ctx context.Context, stream string, from, to int64, limit int) ([]DetectionEventRow, error) {
	if limit < 1 || limit > 10000 {
		limit = 10000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT event_id,session_id,stream_id,type,confidence,bbox_json,track_id,pts,wall_time_ms,calibration_version,model_version,payload_json,created_at FROM detection_events WHERE stream_id=? AND wall_time_ms>=? AND wall_time_ms<=? ORDER BY wall_time_ms,event_id LIMIT ?`, stream, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DetectionEventRow{}
	for rows.Next() {
		var r DetectionEventRow
		if err := rows.Scan(&r.EventID, &r.SessionID, &r.StreamID, &r.Type, &r.Confidence, &r.BBoxJSON, &r.TrackID, &r.PTS, &r.WallTimeMS, &r.CalibrationVersion, &r.ModelVersion, &r.PayloadJSON, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func alertRuleBool(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (s *Store) ResetRuleStreamRuntime(ctx context.Context, streamID string) error {
	escaped := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(streamID)
	_, err := s.db.ExecContext(ctx, `DELETE FROM rule_runtime_state WHERE state_key LIKE ? ESCAPE '\'`, "rule:spatial:%:%:"+escaped+":%")
	return err
}

// SaveBuiltinAlertRuleRows updates the compatibility settings and all builtin
// revisions in one transaction. A concurrent editor aborts the complete batch.
func (s *Store) SaveBuiltinAlertRuleRows(ctx context.Context, rows []AlertRuleRow, source, legacyJSON string) error {
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		res, err := tx.ExecContext(ctx, `UPDATE alert_rules SET name=?,enabled=?,definition_json=?,schema_version=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND deleted_at=0`, r.Name, alertRuleBool(r.Enabled), r.DefinitionJSON, r.SchemaVersion, r.UpdatedAt, r.ID, r.Revision)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			return ErrRuleRevisionConflict
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO alert_rule_revisions (rule_id,revision,definition_json,changed_at,change_source) VALUES (?,?,?,?,?)`, r.ID, r.Revision+1, r.DefinitionJSON, r.UpdatedAt, source); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO settings (key,value_json,updated_at) VALUES ('alert_rules',?,?) ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, legacyJSON, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
