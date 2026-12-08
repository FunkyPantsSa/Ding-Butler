package store

import (
	"context"
	"fmt"
	"strings"
)

// ListRuleSimulationDetections bounds data in SQL before decoding user-visible
// explanations. It never expands a simulation into an unbounded history scan.
func (s *Store) ListRuleSimulationDetections(ctx context.Context, streamIDs []string, from, to int64, limit int) ([]DetectionEventRow, error) {
	if len(streamIDs) == 0 || len(streamIDs) > 32 || limit < 1 || limit > 5001 {
		return nil, fmt.Errorf("invalid simulation query")
	}
	args := []any{from, to}
	marks := make([]string, len(streamIDs))
	for i, id := range streamIDs {
		marks[i] = "?"
		args = append(args, id)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT `+detectionEventColumns+` FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ? AND stream_id IN (`+strings.Join(marks, ",")+`) ORDER BY wall_time_ms ASC, event_id ASC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	return collectDetectionEvents(rows, []DetectionEventRow{})
}
