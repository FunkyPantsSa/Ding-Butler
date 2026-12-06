package store

import (
	"context"
	"database/sql"
)

type RuleMatchDelivery struct {
	RuleMatchRow
	Attempts int
}

func (s *Store) ListDeliverableRuleMatches(ctx context.Context, now int64) ([]RuleMatchDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.rule_id,m.stream_id,m.detection_event_id,m.pts,m.occurred_at,m.candidate_json,m.created_at,COALESCE(f.attempts,0)
		FROM rule_matches m LEFT JOIN rule_match_failures f ON f.match_id=m.id
		WHERE m.completed_at=0 AND (f.match_id IS NULL OR (f.failed_at=0 AND f.next_attempt_at<=?))
		ORDER BY m.created_at,m.id LIMIT 100`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []RuleMatchDelivery{}
	for rows.Next() {
		var m RuleMatchDelivery
		if err := rows.Scan(&m.ID, &m.RuleID, &m.StreamID, &m.DetectionEventID, &m.PTS, &m.OccurredAt, &m.CandidateJSON, &m.CreatedAt, &m.Attempts); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (s *Store) RecordRuleMatchFailure(ctx context.Context, id, reason string, now, nextAttempt, failedAt int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO rule_match_failures (match_id,attempts,reason,updated_at,next_attempt_at,failed_at)
		SELECT id,1,?,?,?,? FROM rule_matches WHERE id=? AND completed_at=0
		ON CONFLICT(match_id) DO UPDATE SET attempts=rule_match_failures.attempts+1,reason=excluded.reason,
		updated_at=excluded.updated_at,next_attempt_at=excluded.next_attempt_at,failed_at=excluded.failed_at`, reason, now, nextAttempt, failedAt, id)
	return err
}

func (s *Store) RetryRuleMatch(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM rule_match_failures WHERE match_id=? AND EXISTS (SELECT 1 FROM rule_matches WHERE id=? AND completed_at=0)`, id, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return sql.ErrNoRows
	}
	return err
}
