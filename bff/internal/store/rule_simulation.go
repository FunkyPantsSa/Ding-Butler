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
	rows, err := s.db.QueryContext(ctx, `SELECT event_id, session_id, stream_id, type, confidence, COALESCE(bbox_json,''), COALESCE(track_id,''), pts, wall_time_ms, calibration_version, COALESCE(model_version,''), COALESCE(payload_json,'{}'), created_at FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ? AND stream_id IN (`+strings.Join(marks, ",")+`) ORDER BY wall_time_ms ASC, event_id ASC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DetectionEventRow{}
	for rows.Next() {
		var d DetectionEventRow
		if err := rows.Scan(&d.EventID, &d.SessionID, &d.StreamID, &d.Type, &d.Confidence, &d.BBoxJSON, &d.TrackID, &d.PTS, &d.WallTimeMS, &d.CalibrationVersion, &d.ModelVersion, &d.PayloadJSON, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
