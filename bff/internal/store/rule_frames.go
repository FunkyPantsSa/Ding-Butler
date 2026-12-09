package store

import (
	"context"
	"database/sql"
	"errors"
)

const ruleFrameSchema = `
CREATE TABLE IF NOT EXISTS rule_analysis_frames (
 stream_id TEXT NOT NULL, session_id TEXT NOT NULL, frame_id INTEGER NOT NULL,
 wall_time_ms INTEGER NOT NULL, frame_json TEXT NOT NULL,
 PRIMARY KEY(stream_id, session_id, frame_id)
);
CREATE INDEX IF NOT EXISTS idx_rule_frames_time ON rule_analysis_frames(wall_time_ms,stream_id);
CREATE TABLE IF NOT EXISTS rule_visits (
 id TEXT PRIMARY KEY, rule_id TEXT NOT NULL, revision INTEGER NOT NULL,
 stream_id TEXT NOT NULL, zone_id TEXT NOT NULL, rule_name TEXT NOT NULL, zone_name TEXT NOT NULL, scope_key TEXT NOT NULL, session_id TEXT NOT NULL,
 start_ms INTEGER NOT NULL, last_ms INTEGER NOT NULL, end_ms INTEGER NOT NULL,
 confirmed_ms INTEGER NOT NULL, expires_at INTEGER NOT NULL, end_reason TEXT NOT NULL,
 visit_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_rule_visits_scope ON rule_visits(scope_key,end_ms);
CREATE INDEX IF NOT EXISTS idx_rule_visits_timeline ON rule_visits(stream_id,zone_id,start_ms);
CREATE INDEX IF NOT EXISTS idx_rule_visits_expiry ON rule_visits(expires_at) WHERE end_reason='';
CREATE INDEX IF NOT EXISTS idx_rule_visits_revision ON rule_visits(rule_id,revision) WHERE end_reason='';
CREATE TABLE IF NOT EXISTS rule_visit_suppressions (
 match_id TEXT NOT NULL, visit_id TEXT NOT NULL REFERENCES rule_visits(id) ON DELETE CASCADE,
 PRIMARY KEY(match_id,visit_id)
);
CREATE INDEX IF NOT EXISTS idx_rule_visit_suppressions_visit ON rule_visit_suppressions(visit_id);
`

type RuleAnalysisFrame struct {
	StreamID, SessionID, JSON string
	FrameID, TimeMS           int64
}

// SaveRuleAnalysisFrame also returns the canonical data for a delivery retry.
func (s *Store) SaveRuleAnalysisFrame(ctx context.Context, f RuleAnalysisFrame) (string, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO rule_analysis_frames(stream_id,session_id,frame_id,wall_time_ms,frame_json)
		VALUES (?,?,?,?,?) ON CONFLICT DO NOTHING`, f.StreamID, f.SessionID, f.FrameID, f.TimeMS, f.JSON)
	if err != nil {
		return "", err
	}
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT frame_json FROM rule_analysis_frames WHERE stream_id=? AND session_id=? AND frame_id=?`,
		f.StreamID, f.SessionID, f.FrameID).Scan(&raw)
	return raw, err
}

func (s *Store) ListRuleAnalysisFrames(ctx context.Context, streams []string, from, to int64, limit int) ([]string, error) {
	if len(streams) == 0 {
		return nil, nil
	}
	args := []any{from, to}
	placeholders := "?"
	for i, stream := range streams {
		if i > 0 {
			placeholders += ",?"
		}
		args = append(args, stream)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT frame_json FROM rule_analysis_frames WHERE wall_time_ms>=? AND wall_time_ms<=?
		AND stream_id IN (`+placeholders+`) ORDER BY wall_time_ms,session_id,frame_id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}

type RuleVisit struct {
	SuppressedBy                                      []string
	RuleName, ZoneName                                string
	ID, RuleID, StreamID, ZoneID, ScopeKey, SessionID string
	Revision                                          int
	StartMS, LastMS, EndMS, ConfirmedMS, ExpiresAt    int64
	EndReason, JSON                                   string
}

const ruleVisitColumns = `id,rule_id,revision,stream_id,zone_id,rule_name,zone_name,scope_key,session_id,start_ms,last_ms,end_ms,confirmed_ms,expires_at,end_reason,visit_json`

func scanRuleVisit(row interface{ Scan(...any) error }) (RuleVisit, error) {
	var v RuleVisit
	err := row.Scan(&v.ID, &v.RuleID, &v.Revision, &v.StreamID, &v.ZoneID, &v.RuleName, &v.ZoneName, &v.ScopeKey, &v.SessionID,
		&v.StartMS, &v.LastMS, &v.EndMS, &v.ConfirmedMS, &v.ExpiresAt, &v.EndReason, &v.JSON)
	return v, err
}

func (s *Store) GetRuleVisit(ctx context.Context, id string) (RuleVisit, error) {
	return scanRuleVisit(s.db.QueryRowContext(ctx, `SELECT `+ruleVisitColumns+` FROM rule_visits WHERE id=?`, id))
}

func (s *Store) ListRuleVisitsSuppressedBy(ctx context.Context, matchID string, limit int) ([]RuleVisit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+ruleVisitColumns+` FROM rule_visits
		WHERE id IN (SELECT visit_id FROM rule_visit_suppressions WHERE match_id=?)
		ORDER BY start_ms DESC,id LIMIT ?`, matchID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var visits []RuleVisit
	for rows.Next() {
		visit, err := scanRuleVisit(rows)
		if err != nil {
			return nil, err
		}
		visits = append(visits, visit)
	}
	return visits, rows.Err()
}

func saveRuleVisit(ctx context.Context, tx *Transaction, v RuleVisit) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO rule_visits(`+ruleVisitColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET last_ms=excluded.last_ms,end_ms=excluded.end_ms,
		confirmed_ms=excluded.confirmed_ms,expires_at=excluded.expires_at,end_reason=excluded.end_reason,
		visit_json=excluded.visit_json WHERE rule_visits.end_reason=''`,
		v.ID, v.RuleID, v.Revision, v.StreamID, v.ZoneID, v.RuleName, v.ZoneName, v.ScopeKey, v.SessionID, v.StartMS,
		v.LastMS, v.EndMS, v.ConfirmedMS, v.ExpiresAt, v.EndReason, v.JSON)
	if err != nil {
		return err
	}
	for _, match := range v.SuppressedBy {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rule_visit_suppressions(match_id,visit_id) VALUES (?,?) ON CONFLICT DO NOTHING`, match, v.ID); err != nil {
			return err
		}
	}
	return nil
}

// RuleVisitHistory reads settled intervals in the same transaction as frame advancement.
type RuleVisitHistory func(scope string, after int64) ([]RuleVisit, error)

type RuleFrameAdvance struct {
	State   string
	Matches []RuleMatchRow
	Visits  []RuleVisit
}

func (s *Store) AdvanceRuleFrame(ctx context.Context, key, ruleID string, revision int, expires int64, advance func(string, RuleVisitHistory) (RuleFrameAdvance, error)) error {
	return s.advanceRuleRuntime(ctx, key, "", expires, func(tx *Transaction, raw string, _ int64) (RuleFrameAdvance, error) {
		query := `SELECT revision FROM alert_rules WHERE id=? AND enabled=1 AND deleted_at=0`
		if s.Driver() == "postgres" {
			query += " FOR SHARE"
		}
		var current int
		err := tx.QueryRowContext(ctx, query, ruleID).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RuleFrameAdvance{}, err
		}
		if current != revision {
			return RuleFrameAdvance{State: raw}, nil
		}
		return advance(raw, func(scope string, after int64) ([]RuleVisit, error) {
			rows, err := tx.QueryContext(ctx, `SELECT `+ruleVisitColumns+` FROM rule_visits
				WHERE scope_key=? AND end_ms>? AND end_reason<>'' ORDER BY start_ms,id`, scope, after)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var visits []RuleVisit
			for rows.Next() {
				v, err := scanRuleVisit(rows)
				if err != nil {
					return nil, err
				}
				visits = append(visits, v)
			}
			return visits, rows.Err()
		})
	})
}

func (s *Store) pruneRuleFrames(ctx context.Context, now int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE rule_visits SET end_ms=last_ms,end_reason='observation_interrupted'
		WHERE end_reason='' AND expires_at<?`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM rule_analysis_frames WHERE wall_time_ms < ?`, now-86400000)
	return err
}
